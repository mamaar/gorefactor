package semantics

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/token"
	gotypes "go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"

	"github.com/mamaar/gorefactor/pkg/types"
)

// FlowDirection is which way a value is followed.
type FlowDirection string

const (
	Forward  FlowDirection = "forward"  // to where the value goes
	Backward FlowDirection = "backward" // to where the value comes from
)

// ValueFlowQuery asks where a value goes, or comes from.
type ValueFlowQuery struct {
	Symbol  string // as in CallGraphQuery
	Package string
	// Value is receiver, parameter[i], result[i], or the name of a parameter or
	// a captured variable, each with the fields to go through, as in
	// receiver.db or parameter[0].Items.Price.
	Value     string
	Direction FlowDirection
	Depth     int // function boundaries to cross in a row
	Limit     int // most steps to return, 0 for all
}

// ValueFlow holds the steps of a value, nearest first. The value itself is
// followed, not what is computed from it, and not a part of it.
type ValueFlow struct {
	Function  string        `json:"function"`
	Value     string        `json:"value"`
	Direction FlowDirection `json:"direction"`
	Steps     []FlowStep    `json:"steps"`
	// Truncated is set when the depth or the limit cut off steps.
	Truncated bool `json:"truncated,omitempty"`
}

// StepKind is how a value gets from one place to the next.
type StepKind string

const (
	StepArgument  StepKind = "argument" // passed to a parameter
	StepReturned  StepKind = "returned"
	StepResult    StepKind = "result" // is the result of a call
	StepStored    StepKind = "stored"
	StepLoaded    StepKind = "loaded"
	StepConverted StepKind = "converted" // to another type, an interface included
	StepMerged    StepKind = "merged"    // is one of the values a variable can have
	StepCaptured  StepKind = "captured"
	StepUnknown   StepKind = "unknown_code" // passed to, or from, code not analysed
	StepMade      StepKind = "made"         // allocated, a constant or a function
	StepParameter StepKind = "parameter"    // given by the callers of the function
)

// FlowStep is one place a value gets to.
type FlowStep struct {
	Kind  StepKind `json:"kind"`
	Value string   `json:"value"` // what holds the value now, in terms of its function
	// From is the place of the step this one follows in the steps, -1 for the
	// value asked for.
	From     int    `json:"from"`
	Function string `json:"function"` // that holds the position
	// Callee is the function called, for a step across a call.
	Callee string `json:"callee,omitempty"`
	// Certainty covers all steps up to this one.
	Certainty Certainty `json:"certainty"`
	Position
}

// ValueFlow follows a value through assignments, memory and calls.
func (p *Program) ValueFlow(ctx context.Context, q ValueFlowQuery) (_ *ValueFlow, err error) {
	if q.Direction != Forward && q.Direction != Backward {
		return nil, fmt.Errorf("direction must be %s or %s, not %q", Forward, Backward, q.Direction)
	}

	if q.Depth < 1 {
		return nil, errors.New("depth must be positive")
	}

	p.lock(ctx)
	defer p.unlock(&err)

	id, err := p.resolve(q.Symbol, q.Package)
	if err != nil {
		return nil, err
	}

	if !p.hasBody(id) {
		return nil, fmt.Errorf("%s has no body to analyse", id)
	}

	t := &tracer{
		p: p, q: q, out: &ValueFlow{Function: id, Value: q.Value, Direction: q.Direction, Steps: []FlowStep{}},
		flows: make(map[*ssa.Function]*flow), frames: make(map[frame]*frame), seen: make(map[item]bool), reported: make(map[reportKey]int),
	}

	for _, fn := range p.byID[id] {
		if len(fn.Blocks) == 0 {
			continue
		}

		err := t.begin(fn, q.Value)
		if err != nil {
			return nil, err
		}
	}

	for len(t.queue) > 0 {
		p.checkCanceled()

		next := t.queue[0]
		t.queue = t.queue[1:]

		if q.Direction == Forward {
			t.forward(next)
		} else {
			t.backward(next)
		}
	}

	return t.out, nil
}

// flowOf returns the values of fn, analysed with the summaries of its callees.
func (p *Program) flowOf(fn *ssa.Function) *flow {
	p.checkCanceled()
	p.summarize([]*ssa.Function{fn})

	members := make(map[*ssa.Function]bool)

	for _, g := range p.callGroups() {
		if g.recursive && slices.Contains(g.fns, fn) {
			for _, member := range g.fns {
				members[member] = true
			}
		}
	}

	return p.analyze(fn, members, p.summaryOf)
}

// frame is a chain of calls entered, innermost first, so that a value goes
// back to the call it came from. The nil frame has any caller.
type frame struct {
	call  ssa.CallInstruction
	outer *frame
}

// item is a value, or a location, that holds what is followed.
type item struct {
	fn    *ssa.Function
	frame *frame
	value ssa.Value
	index int // of the result, for a value that is a tuple
	loc   loc // when value is nil
	// written is set for a location the value was stored to on the way, so
	// that callers can see it there.
	written bool
}

type reached struct {
	item
	step  int // that led to the item
	may   bool
	depth int // calls crossed
}

// place is an instruction, or a parameter.
type place interface {
	Parent() *ssa.Function
	Pos() token.Pos
}

type reportKey struct {
	kind  StepKind
	at    place
	value string
}

type tracer struct {
	p        *Program
	q        ValueFlowQuery
	out      *ValueFlow
	flows    map[*ssa.Function]*flow
	frames   map[frame]*frame
	seen     map[item]bool
	reported map[reportKey]int
	queue    []reached
	globals  map[*ssa.Global][]*ssa.Function // that use each
}

func (t *tracer) flow(fn *ssa.Function) *flow {
	a := t.flows[fn]
	if a == nil {
		a = t.p.flowOf(fn)
		t.flows[fn] = a
	}

	return a
}

// begin queues what name means in fn.
func (t *tracer) begin(fn *ssa.Function, name string) error {
	at := len(name)

	for _, sep := range []string{".", "[*]", "[key]"} {
		i := strings.Index(name, sep)
		if i >= 0 {
			at = min(at, i)
		}
	}

	base, steps := name[:at], name[at:]

	v, results, err := start(fn, base)
	if err != nil {
		return err
	}

	if results < 0 && steps == "" {
		t.push(item{fn: fn, value: v, index: -1}, reached{step: -1})
		return nil
	}

	if results < 0 {
		_, captured := v.(*ssa.FreeVar)

		l, err := t.place(fn, v, captured, steps)
		if err != nil {
			return err
		}

		t.push(item{fn: fn, loc: l}, reached{step: -1})

		return nil
	}

	for _, b := range fn.Blocks {
		ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return)
		if !ok {
			continue
		}

		v := ret.Results[results]
		if steps == "" {
			t.push(item{fn: fn, value: v, index: -1}, reached{step: -1})
			continue
		}

		l, err := t.place(fn, v, false, steps)
		if err != nil {
			return err
		}

		t.push(item{fn: fn, loc: l}, reached{step: -1})
	}

	return nil
}

// start returns the parameter or captured variable name means in fn, or the
// index of the result it means, -1 for none.
func start(fn *ssa.Function, name string) (ssa.Value, int, error) {
	kind, rest, indexed := strings.Cut(name, "[")
	i, err := strconv.Atoi(strings.TrimSuffix(rest, "]"))
	indexed = indexed && err == nil && i >= 0

	receivers := 0
	if fn.Signature.Recv() != nil {
		receivers = 1
	}

	switch {
	case name == "":
		return nil, 0, invalid("a value is needed: receiver, parameter[i], result[i], or the name of a parameter")
	case name == "receiver" && receivers == 0:
		return nil, 0, invalid("%s has no receiver", fn.Name())
	case name == "receiver":
		return fn.Params[0], -1, nil
	case indexed && kind == "parameter" && i+receivers < len(fn.Params):
		return fn.Params[i+receivers], -1, nil
	case indexed && kind == "result" && i < fn.Signature.Results().Len():
		return nil, i, nil
	case indexed && kind == "result":
		return nil, 0, invalid("%s has no result %d", fn.Name(), i)
	}

	for _, param := range fn.Params {
		if param.Name() == name {
			return param, -1, nil
		}
	}

	for _, v := range fn.FreeVars {
		if v.Name() == name {
			return v, -1, nil
		}
	}

	return nil, 0, invalid("%s has no parameter or captured variable %s", fn.Name(), name)
}

func invalid(format string, args ...any) error {
	return &types.RefactorError{Type: types.InvalidOperation, Message: fmt.Sprintf(format, args...)}
}

// place returns the location steps lead to from v, as in ".Items[*].Price". For a captured variable v is its
// address.
func (t *tracer) place(fn *ssa.Function, v ssa.Value, address bool, steps string) (loc, error) {
	a := t.flow(fn)
	typ := v.Type()

	held := a.of(v)
	if len(held) == 0 {
		return loc{}, invalid("%s is not known to point to an object", v.Name())
	}

	at := held[0].loc
	if address {
		at.path = t.p.paths.add(at.path, derefElem(typ))
		typ = pointee(typ)
	}

	for steps != "" {
		rest, ok := strings.CutPrefix(steps, "[*]")
		if ok {
			of := elementOf(typ)
			if of == nil {
				return loc{}, invalid("%s has no elements", typeName(typ))
			}

			at.path = t.p.paths.add(at.path, indexElem(typ))
			typ, steps = of, rest

			continue
		}

		rest, ok = strings.CutPrefix(steps, "[key]")
		if ok {
			m, ok := typ.Underlying().(*gotypes.Map)
			if !ok {
				return loc{}, invalid("%s has no keys", typeName(typ))
			}

			at.path = t.p.paths.add(at.path, keyElem(typ))
			typ, steps = m.Key(), rest

			continue
		}

		name := strings.TrimPrefix(steps, ".")
		steps = ""

		end := strings.IndexAny(name, ".[")
		if end >= 0 {
			name, steps = name[:end], name[end:]
		}

		st, ok := pointee(typ).Underlying().(*gotypes.Struct)
		if !ok {
			return loc{}, invalid("%s has no field %s", typeName(typ), name)
		}

		i := 0
		for i < st.NumFields() && st.Field(i).Name() != name {
			i++
		}

		if i == st.NumFields() {
			return loc{}, invalid("%s has no field %s", typeName(typ), name)
		}

		at.path = t.p.paths.add(at.path, fieldElem(typ, i))
		typ = st.Field(i).Type()
	}

	return at, nil
}

func (t *tracer) push(it item, r reached) {
	if t.seen[it] {
		return
	}

	t.seen[it] = true
	r.item = it
	t.queue = append(t.queue, r)
}

// report adds a step after from, unless the same is there from another call
// chain, and returns what continues from it. ok is false when a bound is hit.
// Steps in a wrapper are not shown: the source has no such function.
func (t *tracer) report(from reached, kind StepKind, at place, value, callee string, may bool) (r reached, ok bool) {
	may = may || from.may
	if isWrapper(at.Parent()) {
		return reached{step: from.step, may: may, depth: from.depth}, true
	}

	pos := at.Pos()

	instr, ok := at.(ssa.Instruction)
	if ok {
		pos = positionOf(instr)
	}

	key := reportKey{kind, at, value + " " + callee}

	i, known := t.reported[key]
	if !known {
		if t.q.Limit > 0 && len(t.out.Steps) >= t.q.Limit {
			t.out.Truncated = true
			return reached{}, false
		}

		i = len(t.out.Steps)
		t.reported[key] = i
		t.out.Steps = append(t.out.Steps, FlowStep{
			Kind: kind, Value: value, From: from.step, Function: t.p.idFor(at.Parent()), Callee: callee,
			Certainty: certainty(may), Position: t.p.position(pos),
		})
	}

	return reached{step: i, may: may, depth: from.depth}, true
}

// crossed returns how many calls a call in fn counts for: a wrapper and what it
// calls are one.
func crossed(fn *ssa.Function) int {
	if isWrapper(fn) {
		return 0
	}

	return 1
}

// tooDeep reports whether a call in the function of it is more calls away than
// asked for.
func (t *tracer) tooDeep(it reached) bool {
	if it.depth+crossed(it.fn) <= t.q.Depth {
		return false
	}

	t.out.Truncated = true

	return true
}

// into returns the frame inside call.
func (t *tracer) into(f *frame, call ssa.CallInstruction) *frame {
	key := frame{call, f}
	if t.frames[key] == nil {
		t.frames[key] = &key
	}

	return t.frames[key]
}

// outward returns the sites a value leaves the function of it to: the one it
// was entered by, or all that may call it.
func (t *tracer) outward(it reached) (sites []*site, outer *frame) {
	if it.frame != nil {
		return []*site{t.p.graph.byInstr[it.frame.call]}, it.frame.outer
	}

	for _, s := range t.p.graph.direct[it.fn] {
		if it.depth+crossed(s.caller) > t.q.Depth {
			t.out.Truncated = true
			continue
		}

		sites = append(sites, s)
	}

	return sites, nil
}

func targetOf(s *site, fn *ssa.Function) target {
	return s.targets[slices.IndexFunc(s.targets, func(t target) bool { return t.fn == fn })]
}

// access is an instruction that moves a value from or to memory.
type access struct {
	at    ssa.Instruction
	value ssa.Value // loaded or stored
	index int       // of value when it is a tuple
	locs  []locMay
}

// loads returns the instructions of the function that read memory.
func (a *flow) loads() []access {
	var out []access

	add := func(instr ssa.Instruction, from ssa.Value, e elem, commaOK bool, index int) {
		if !commaOK {
			index = -1
		}

		out = append(out, access{instr, instr.(ssa.Value), index, a.steps(a.of(from), e)})
	}

	for instr := range a.instructions() {
		switch v := instr.(type) {
		case *ssa.UnOp:
			switch v.Op {
			case token.MUL:
				add(v, v.X, derefElem(v.X.Type()), false, 0)
			case token.ARROW:
				add(v, v.X, indexElem(v.X.Type()), v.CommaOk, 0)
			}
		case *ssa.Field:
			add(v, v.X, fieldElem(v.X.Type(), v.Field), false, 0)
		case *ssa.Index:
			add(v, v.X, indexElem(v.X.Type()), false, 0)
		case *ssa.Lookup:
			add(v, v.X, indexElem(v.X.Type()), v.CommaOk, 0)
		case *ssa.Next:
			if !v.IsString {
				add(v, v.Iter, keyElem(v.Iter.(*ssa.Range).X.Type()), true, 1)
				add(v, v.Iter, indexElem(v.Iter.(*ssa.Range).X.Type()), true, 2)
			}
		case *ssa.Select:
			received := 2

			for _, state := range v.States {
				if state.Dir == gotypes.RecvOnly {
					add(v, state.Chan, indexElem(state.Chan.Type()), true, received)

					received++
				}
			}
		}
	}

	return out
}

// stores returns the instructions of the function that write memory.
func (a *flow) stores() []access {
	var out []access

	for instr := range a.instructions() {
		switch v := instr.(type) {
		case *ssa.Store:
			out = append(out, access{v, v.Val, -1, a.steps(a.of(v.Addr), derefElem(v.Addr.Type()))})
		case *ssa.MapUpdate:
			out = append(out, access{v, v.Value, -1, a.steps(a.of(v.Map), indexElem(v.Map.Type()))})
			out = append(out, access{v, v.Key, -1, a.steps(a.of(v.Map), keyElem(v.Map.Type()))})
		case *ssa.Send:
			out = append(out, access{v, v.X, -1, a.steps(a.of(v.Chan), indexElem(v.Chan.Type()))})
		case *ssa.Select:
			for _, state := range v.States {
				if state.Dir == gotypes.SendOnly {
					out = append(out, access{v, state.Send, -1, a.steps(a.of(state.Chan), indexElem(state.Chan.Type()))})
				}
			}
		}
	}

	return out
}

// spread is a call of append or copy, which stores the elements of one slice as
// those of another.
type spread struct {
	at       ssa.CallInstruction
	from, to []locMay
}

func (a *flow) spreads() []spread {
	var out []spread

	for instr := range a.instructions() {
		call, ok := instr.(*ssa.Call)
		if !ok || len(call.Call.Args) < 2 || elementOf(call.Call.Args[1].Type()) == nil {
			continue
		}

		builtin, ok := call.Call.Value.(*ssa.Builtin)
		if !ok {
			continue
		}

		args := call.Call.Args
		e := indexElem(args[0].Type())
		from, old := a.steps(a.of(args[1]), e), a.steps(a.of(args[0]), e)

		switch builtin.Name() {
		case "copy":
			out = append(out, spread{call, from, old})
		case "append":
			out = append(out, spread{call, from, a.steps(a.of(call), e)}, spread{call, old, a.steps(a.made(call, call.Type(), false), e)})
		}
	}

	return out
}

func (a *flow) instructions() func(yield func(ssa.Instruction) bool) {
	return func(yield func(ssa.Instruction) bool) {
		for _, b := range a.fn.Blocks {
			for _, instr := range b.Instrs {
				if !yield(instr) {
					return
				}
			}
		}
	}
}

// same reports whether x and y are, or may be, the same place.
func (t *tracer) same(x, y loc) (same, may bool) {
	if x.origin != y.origin {
		return false, false
	}

	px, py := whole(x.path), whole(y.path)
	if px == py {
		return true, px.open || px.hasIndex()
	}

	if px.open {
		_, under := t.p.paths.closed(py).under(t.p.paths.closed(px))
		if under {
			return true, true
		}
	}

	if py.open {
		_, under := t.p.paths.closed(px).under(t.p.paths.closed(py))
		return under, true
	}

	return false, false
}

// matching returns the access among all that is to l.
func (t *tracer) matching(all []access, l loc, visit func(x access, may bool)) {
	for _, x := range all {
		for _, at := range x.locs {
			same, may := t.same(at.loc, l)
			if same {
				visit(x, may || at.may || len(x.locs) > 1)
				break
			}
		}
	}
}

// spreadTo calls visit with where from, places that x moves, takes l.
func (t *tracer) spreadTo(from, to []locMay, l loc, visit func(locMay)) {
	for _, f := range from {
		if f.origin != l.origin {
			continue
		}

		rest, under := whole(t.p.paths.closed(l.path)).under(whole(t.p.paths.closed(f.path)))
		if !under {
			continue
		}

		for _, dest := range to {
			moved := t.p.paths.extend(dest.loc, rest)
			if moved != l {
				visit(locMay{moved, true})
			}
		}
	}
}

// beyond returns the steps from what v refers to on to l, or false when l is
// not part of it. They continue from a parameter that is given v.
func (t *tracer) beyond(v val, l loc) ([]elem, bool) {
	if v.origin != l.origin {
		return nil, false
	}

	rest, under := whole(t.p.paths.closed(l.path)).under(whole(t.p.paths.closed(v.path)))
	if !under || !v.addr && len(rest) == 0 {
		return nil, false
	}

	if v.addr && (len(rest) == 0 || !v.aggregate()) {
		rest = slices.Concat([]elem{{kind: elemDeref, aggregate: v.aggregate()}}, rest)
	}

	return rest, true
}

// inside returns the locations of the callee that l is, for the arguments and
// captured variables of s that lead to it.
func (t *tracer) inside(a *flow, s *site, callee target, l loc) []locMay {
	if callee.kind == KindCallback {
		return nil
	}

	var out []locMay

	add := func(given ssa.Value, param origin) {
		o := t.p.paths.origin(param)

		vs := a.of(given)
		for _, v := range vs {
			for _, name := range t.names(a, l) {
				rest, ok := t.beyond(v, name.loc)
				if !ok {
					continue
				}

				at := t.p.paths.extend(loc{o, rootPath}, rest)
				if l.path.open {
					at.path = t.p.paths.opened(at.path)
				}

				out = append(out, locMay{at, name.may || v.may || len(vs) > 1})
			}
		}
	}

	for i, arg := range argsOf(s) {
		if i < len(callee.fn.Params) {
			add(arg, paramOrigin(callee.fn, i))
		}
	}

	mc, ok := s.instr.Common().Value.(*ssa.MakeClosure)
	if ok && mc.Fn == callee.fn {
		for i, b := range mc.Bindings {
			add(b, captureOrigin(callee.fn, i))
		}
	}

	return compactLocs(out)
}

func compactLocs(locs []locMay) []locMay {
	var out []locMay

	for _, l := range locs {
		if !slices.ContainsFunc(out, func(have locMay) bool { return have.loc == l.loc }) {
			out = append(out, l)
		}
	}

	return out
}

// names returns l and the other ways to it, by way of objects of the function
// that hold a pointer to the object l is part of.
func (t *tracer) names(a *flow, l loc) []locMay {
	out := []locMay{{l, false}}

	for i := 0; i < len(out) && len(out) < maxVals; i++ {
		for _, o := range a.origins {
			for _, c := range a.cells[o] {
				if !c.stores || c.flat || c.val.origin != out[i].origin {
					continue
				}

				rest, ok := t.beyond(val{ref: c.val}, out[i].loc)
				if !ok {
					continue
				}

				at := t.p.paths.extend(c.loc, rest)
				if !slices.ContainsFunc(out, func(have locMay) bool { return have.loc == at }) {
					out = append(out, locMay{at, true})
				}
			}
		}
	}

	return out
}

// usersOf returns the functions that refer to g.
func (t *tracer) usersOf(g *ssa.Global) []*ssa.Function {
	if t.globals == nil {
		t.globals = make(map[*ssa.Global][]*ssa.Function)

		for _, fn := range t.p.funcs {
			for _, b := range fn.Blocks {
				for _, instr := range b.Instrs {
					for _, op := range instr.Operands(nil) {
						g, ok := (*op).(*ssa.Global)
						if ok && (len(t.globals[g]) == 0 || t.globals[g][len(t.globals[g])-1] != fn) {
							t.globals[g] = append(t.globals[g], fn)
						}
					}
				}
			}
		}
	}

	return t.globals[g]
}

func (t *tracer) forward(it reached) {
	if it.value == nil {
		t.forwardPlace(it)
		return
	}

	refs := it.value.Referrers()
	if refs == nil {
		return
	}

	a := t.flow(it.fn)
	carry := func(kind StepKind, instr ssa.Instruction, name string, may bool) {
		next, ok := t.report(it, kind, instr, name, "", may)
		if ok {
			t.push(item{fn: it.fn, frame: it.frame, value: instr.(ssa.Value), index: -1}, next)
		}
	}

	for _, instr := range *refs {
		switch v := instr.(type) {
		case *ssa.Extract:
			if v.Index == it.index {
				t.push(item{fn: it.fn, frame: it.frame, value: v, index: -1}, it)
			}
		case *ssa.Phi:
			carry(StepMerged, v, cmpName(v.Comment, v.Name()), true)
		case *ssa.ChangeType, *ssa.Convert, *ssa.MultiConvert, *ssa.ChangeInterface, *ssa.MakeInterface, *ssa.SliceToArrayPointer:
			carry(StepConverted, v, typeName(v.(ssa.Value).Type()), false)
		case *ssa.Slice:
			if v.X == it.value && elementOf(v.Type()) != nil {
				carry(StepConverted, v, "slice", false)
			}
		case *ssa.TypeAssert:
			next, ok := t.report(it, StepConverted, v, typeName(v.AssertedType), "", false)
			if ok {
				t.push(item{fn: it.fn, frame: it.frame, value: v, index: tupleIndex(v.CommaOk)}, next)
			}
		case *ssa.Return:
			for i, result := range v.Results {
				if result == it.value {
					t.leave(it, v, i, false)
				}
			}
		case *ssa.MakeClosure:
			for i, b := range v.Bindings {
				if b == it.value {
					t.capture(it, v, i, item{value: v.Fn.(*ssa.Function).FreeVars[i], index: -1}, false)
				}
			}
		case ssa.CallInstruction:
			t.pass(it, v)
		}
	}

	for _, x := range a.stores() {
		if x.value == it.value {
			t.stored(it, x)
		}
	}
}

func cmpName(comment, name string) string {
	if comment != "" {
		return comment
	}

	return name
}

func tupleIndex(commaOK bool) int {
	if commaOK {
		return 0
	}

	return -1
}

func (t *tracer) stored(it reached, x access) {
	for _, l := range x.locs {
		next, ok := t.report(it, StepStored, x.at, t.p.name(it.fn, l.loc, false), "", l.may || len(x.locs) > 1)
		if ok {
			t.push(item{fn: it.fn, frame: it.frame, loc: l.loc, written: true}, next)
		}
	}
}

// leave follows result i of the function to its callers.
func (t *tracer) leave(it reached, at *ssa.Return, i int, may bool) {
	next, ok := t.report(it, StepReturned, at, "result["+strconv.Itoa(i)+"]", "", may)
	if !ok {
		return
	}

	sites, outer := t.outward(it)
	for _, s := range sites {
		call, ok := s.instr.(*ssa.Call)
		if !ok || targetOf(s, it.fn).kind == KindCallback {
			continue
		}

		result, ok := t.report(next, StepResult, call, "result["+strconv.Itoa(i)+"]", t.p.idFor(it.fn), targetOf(s, it.fn).resolution != Exact)
		if !ok {
			continue
		}

		if it.frame == nil {
			result.depth += crossed(s.caller)
		}

		index := -1
		if it.fn.Signature.Results().Len() > 1 {
			index = i
		}

		t.push(item{fn: call.Parent(), frame: outer, value: call, index: index}, result)
	}
}

// pass follows an argument of call into the callees.
func (t *tracer) pass(it reached, call ssa.CallInstruction) {
	s := t.p.graph.byInstr[call]
	if s == nil {
		t.passBuiltin(it, call)
		return
	}

	for i, arg := range argsOf(s) {
		if arg != it.value {
			continue
		}

		for _, callee := range s.targets {
			if callee.kind == KindCallback {
				continue
			}

			may := callee.resolution != Exact
			if len(callee.fn.Blocks) == 0 || i >= len(callee.fn.Params) {
				t.report(it, StepUnknown, call, "argument", t.p.idFor(callee.fn), may)
				continue
			}

			if t.tooDeep(it) {
				continue
			}

			next, ok := t.report(it, StepArgument, call, paramName(callee.fn, i), t.p.idFor(callee.fn), may)
			if ok {
				next.depth += crossed(it.fn)
				t.push(item{fn: callee.fn, frame: t.into(it.frame, call), value: callee.fn.Params[i], index: -1}, next)
			}
		}

		if s.open || s.resolution == Unresolved {
			t.report(it, StepUnknown, call, "argument", calledName(s), true)
		}
	}
}

func (t *tracer) passBuiltin(it reached, call ssa.CallInstruction) {
	args := call.Common().Args
	if call.Common().Value.Name() == "append" && args[0] == it.value {
		next, ok := t.report(it, StepConverted, call, "append", "", true)
		if ok && call.Value() != nil {
			t.push(item{fn: it.fn, frame: it.frame, value: call.Value(), index: -1}, next)
		}
	}
}

// capture follows a variable into a closure.
func (t *tracer) capture(it reached, mc *ssa.MakeClosure, i int, in item, may bool) {
	in.fn = mc.Fn.(*ssa.Function)

	if t.tooDeep(it) {
		return
	}

	next, ok := t.report(it, StepCaptured, mc, "captured "+in.fn.FreeVars[i].Name(), t.p.idFor(in.fn), may)
	if ok {
		next.depth += crossed(it.fn)
		t.push(in, next)
	}
}

// forwardPlace follows what a location holds.
func (t *tracer) forwardPlace(it reached) {
	a := t.flow(it.fn)

	t.matching(a.loads(), it.loc, func(x access, may bool) {
		vs := a.of(x.at.(ssa.Value))

		next, ok := t.report(it, StepLoaded, x.at, t.p.name(it.fn, it.loc, false), "", may || x.index < 0 && len(vs) > 0 && (len(vs) > 1 || vs[0].may))
		if ok {
			t.push(item{fn: it.fn, frame: it.frame, value: x.value, index: x.index}, next)
		}
	})

	// Copying an object copies what is in it.
	for _, x := range a.stores() {
		if !isAggregate(x.value.Type()) {
			continue
		}

		for _, v := range a.of(x.value) {
			rest, ok := t.beyond(v, it.loc)
			if !ok || v.addr {
				continue
			}

			for _, l := range x.locs {
				t.stored(it, access{at: x.at, value: x.value, locs: []locMay{{t.p.paths.extend(l.loc, rest), l.may || v.may}}})
			}
		}
	}

	for _, x := range a.spreads() {
		t.spreadTo(x.from, x.to, it.loc, func(l locMay) { t.stored(it, access{at: x.at, locs: []locMay{l}}) })
	}

	for instr := range a.instructions() {
		switch v := instr.(type) {
		case *ssa.MakeClosure:
			t.captureWith(it, a, v)
		case ssa.CallInstruction:
			t.passWith(it, a, v)
		}
	}

	t.leaveWith(it, a)
}

// captureWith follows a location into a closure that captures the way to it.
func (t *tracer) captureWith(it reached, a *flow, mc *ssa.MakeClosure) {
	fn := mc.Fn.(*ssa.Function)

	for i, b := range mc.Bindings {
		for _, v := range a.of(b) {
			rest, ok := t.beyond(v, it.loc)
			if !ok {
				continue
			}

			captured := loc{t.p.paths.origin(captureOrigin(fn, i)), rootPath}
			t.capture(it, mc, i, item{loc: t.p.paths.extend(captured, rest)}, v.may)
		}
	}
}

// passWith follows a location into the callees given a way to it that use it.
func (t *tracer) passWith(it reached, a *flow, call ssa.CallInstruction) {
	s := t.p.graph.byInstr[call]
	if s == nil {
		return
	}

	for _, callee := range s.targets {
		sum := t.p.summaries[callee.fn]
		if sum == nil {
			if t.leads(a, s, it.loc) {
				t.report(it, StepUnknown, call, "argument", t.p.idFor(callee.fn), callee.resolution != Exact)
			}

			continue
		}

		for _, l := range t.inside(a, s, callee, it.loc) {
			captured := l.origin.kind == originCapture // followed from where the closure is made
			if captured || !t.uses(sum, l.loc) || t.tooDeep(it) {
				continue
			}

			next, ok := t.report(it, StepArgument, call, t.p.name(callee.fn, l.loc, false), t.p.idFor(callee.fn), l.may || callee.resolution != Exact)
			if ok {
				next.depth += crossed(it.fn)
				t.push(item{fn: callee.fn, frame: t.into(it.frame, call), loc: l.loc}, next)
			}
		}
	}

	if (s.open || s.resolution == Unresolved) && t.leads(a, s, it.loc) {
		t.report(it, StepUnknown, call, "argument", calledName(s), true)
	}
}

// leads reports whether code given the arguments of s can get to l.
func (t *tracer) leads(a *flow, s *site, l loc) bool {
	names := t.names(a, l)

	return slices.ContainsFunc(argsOf(s), func(arg ssa.Value) bool {
		return slices.ContainsFunc(a.of(arg), func(v val) bool {
			return slices.ContainsFunc(names, func(name locMay) bool {
				_, ok := t.beyond(v, name.loc)
				return ok
			})
		})
	})
}

// uses reports whether a function reads l, or hands on what is there.
func (t *tracer) uses(sum *summary, l loc) bool {
	for _, e := range sum.effects {
		if e.loc.path == nil || e.op == Write {
			continue
		}

		same, _ := t.same(e.loc, l)
		if same {
			return true
		}
	}

	return slices.ContainsFunc(sum.results, func(vs vals) bool {
		return slices.ContainsFunc(vs, func(v val) bool {
			_, part := t.beyond(v, l)
			return part || v.loc == l
		})
	})
}

// leaveWith follows a location to where the callers, or any function for a
// global variable, find it.
func (t *tracer) leaveWith(it reached, a *flow) {
	if it.loc.origin.kind == originGlobal {
		it.may = true

		for _, fn := range t.usersOf(it.loc.origin.global) {
			t.push(item{fn: fn, loc: it.loc}, it)
		}

		return
	}

	if !it.written && !a.owns(it.loc.origin) {
		return
	}

	sites, outer := t.outward(it)
	for _, s := range sites {
		callee := targetOf(s, it.fn)
		caller := t.flow(s.caller)
		tr := translation{a: caller, call: s.instr, target: callee, sum: t.p.summaries[it.fn]}

		_, handedOut := tr.sum.ordinals[it.loc.origin]
		if a.owns(it.loc.origin) && !handedOut {
			continue
		}

		for _, l := range tr.locs(it.loc) {
			next := it
			next.may = next.may || l.may || callee.resolution != Exact

			if it.frame == nil {
				next.depth += crossed(s.caller)
			}

			t.push(item{fn: s.caller, frame: outer, loc: l.loc, written: true}, next)
		}
	}
}

func (t *tracer) backward(it reached) {
	if it.value == nil {
		t.backwardPlace(it)
		return
	}

	a := t.flow(it.fn)
	from := func(kind StepKind, at ssa.Instruction, name string, v ssa.Value, may bool) {
		next, ok := t.report(it, kind, at, name, "", may)
		if ok {
			t.back(item{fn: it.fn, frame: it.frame, value: v, index: -1}, next, at)
		}
	}

	switch v := it.value.(type) {
	case *ssa.Parameter:
		if it.frame == nil && it.step >= 0 {
			next, ok := t.report(it, StepParameter, v, paramName(it.fn, slices.Index(it.fn.Params, v)), "", false)
			if !ok {
				return
			}

			it.step = next.step
		}

		t.backToCallers(it, slices.Index(it.fn.Params, v))
	case *ssa.FreeVar:
		t.backToBindings(it, slices.Index(it.fn.FreeVars, v))
	case *ssa.Phi:
		for _, edge := range v.Edges {
			from(StepMerged, v, cmpName(v.Comment, v.Name()), edge, true)
		}
	case *ssa.ChangeType:
		from(StepConverted, v, typeName(v.Type()), v.X, false)
	case *ssa.Convert:
		from(StepConverted, v, typeName(v.Type()), v.X, false)
	case *ssa.MultiConvert:
		from(StepConverted, v, typeName(v.Type()), v.X, false)
	case *ssa.ChangeInterface:
		from(StepConverted, v, typeName(v.Type()), v.X, false)
	case *ssa.MakeInterface:
		from(StepConverted, v, typeName(v.Type()), v.X, false)
	case *ssa.SliceToArrayPointer:
		from(StepConverted, v, typeName(v.Type()), v.X, false)
	case *ssa.Slice:
		if elementOf(v.X.Type()) != nil {
			from(StepConverted, v, "slice", v.X, false)
		}
	case *ssa.TypeAssert:
		from(StepConverted, v, typeName(v.AssertedType), v.X, false)
	case *ssa.Extract:
		t.push(item{fn: it.fn, frame: it.frame, value: v.Tuple, index: v.Index}, it)
	case *ssa.Call:
		t.backToResults(it, v)
	case *ssa.Alloc, *ssa.MakeMap, *ssa.MakeSlice, *ssa.MakeChan, *ssa.MakeClosure:
		t.report(it, StepMade, v.(ssa.Instruction), t.p.name(it.fn, a.of(it.value)[0].loc, false), "", false)
	}

	for _, x := range a.loads() {
		if x.value != it.value || x.index != it.index {
			continue
		}

		for _, l := range x.locs {
			vs := a.of(it.value)

			next, ok := t.report(it, StepLoaded, x.at, t.p.name(it.fn, l.loc, false), "", l.may || len(x.locs) > 1 || len(vs) > 0 && (len(vs) > 1 || vs[0].may))
			if ok {
				t.push(item{fn: it.fn, frame: it.frame, loc: l.loc}, next)
			}
		}
	}
}

func (t *tracer) backToCallers(it reached, i int) {
	sites, outer := t.outward(it)
	for _, s := range sites {
		callee := targetOf(s, it.fn)
		args := argsOf(s)

		if callee.kind == KindCallback || i >= len(args) {
			t.report(it, StepUnknown, s.instr, paramName(it.fn, i), calledName(s), true)
			continue
		}

		next, ok := t.report(it, StepArgument, s.instr, paramName(it.fn, i), t.p.idFor(it.fn), callee.resolution != Exact)
		if !ok {
			continue
		}

		if it.frame == nil {
			next.depth += crossed(s.caller)
		}

		t.back(item{fn: s.caller, frame: outer, value: args[i], index: -1}, next, s.instr)
	}
}

// back goes on to it, or reports what at uses when it is not made by an
// instruction: a constant or a function.
func (t *tracer) back(it item, from reached, at ssa.Instruction) {
	switch v := it.value.(type) {
	case *ssa.Const:
		t.report(from, StepMade, at, "constant "+v.Name(), "", false)
	case *ssa.Function:
		t.report(from, StepMade, at, "function "+t.p.idFor(v), "", false)
	default:
		t.push(it, from)
	}
}

func (t *tracer) backToBindings(it reached, i int) {
	for _, mc := range t.p.graph.closures[it.fn] {
		next, ok := t.report(it, StepCaptured, mc, "captured "+it.fn.FreeVars[i].Name(), t.p.idFor(it.fn), len(t.p.graph.closures[it.fn]) > 1)
		if ok {
			t.push(item{fn: mc.Parent(), value: mc.Bindings[i], index: -1}, next)
		}
	}
}

func (t *tracer) backToResults(it reached, call *ssa.Call) {
	s := t.p.graph.byInstr[call]
	if s == nil {
		if call.Call.Value.Name() == "append" {
			next, ok := t.report(it, StepConverted, call, "append", "", true)
			if ok {
				t.push(item{fn: it.fn, frame: it.frame, value: call.Call.Args[0], index: -1}, next)
			}
		}

		return
	}

	i := max(it.index, 0)

	for _, callee := range s.targets {
		may := callee.resolution != Exact

		if callee.kind == KindCallback {
			continue
		}

		if len(callee.fn.Blocks) == 0 {
			t.report(it, StepUnknown, call, "result["+strconv.Itoa(i)+"]", t.p.idFor(callee.fn), may)
			continue
		}

		if t.tooDeep(it) {
			continue
		}

		next, ok := t.report(it, StepResult, call, "result["+strconv.Itoa(i)+"]", t.p.idFor(callee.fn), may)
		if !ok {
			continue
		}

		next.depth += crossed(it.fn)
		inner := t.into(it.frame, call)

		for _, b := range callee.fn.Blocks {
			ret, ok := b.Instrs[len(b.Instrs)-1].(*ssa.Return)
			if ok {
				t.back(item{fn: callee.fn, frame: inner, value: ret.Results[i], index: -1}, next, ret)
			}
		}
	}

	if s.open || s.resolution == Unresolved {
		t.report(it, StepUnknown, call, "result["+strconv.Itoa(i)+"]", calledName(s), true)
	}
}

// backwardPlace finds what was stored to a location.
func (t *tracer) backwardPlace(it reached) {
	a := t.flow(it.fn)

	stores := 0

	t.matching(a.stores(), it.loc, func(access, bool) { stores++ })
	t.matching(a.stores(), it.loc, func(x access, may bool) {
		next, ok := t.report(it, StepStored, x.at, t.p.name(it.fn, it.loc, false), "", may || stores > 1)
		if ok {
			t.back(item{fn: it.fn, frame: it.frame, value: x.value, index: -1}, next, x.at)
		}
	})

	for _, x := range a.spreads() {
		t.spreadTo(x.to, x.from, it.loc, func(l locMay) {
			next, ok := t.report(it, StepStored, x.at, t.p.name(it.fn, it.loc, false), "", true)
			if ok {
				t.push(item{fn: it.fn, frame: it.frame, loc: l.loc}, next)
			}
		})
	}

	for instr := range a.instructions() {
		call, ok := instr.(ssa.CallInstruction)
		if ok && t.p.graph.byInstr[call] != nil {
			t.backInto(it, a, t.p.graph.byInstr[call])
		}
	}

	if it.loc.origin.kind == originGlobal {
		it.may = true

		for _, fn := range t.usersOf(it.loc.origin.global) {
			t.push(item{fn: fn, loc: it.loc}, it)
		}

		return
	}

	if it.loc.origin.kind != originParam && it.loc.origin.kind != originCapture {
		return
	}

	sites, outer := t.outward(it)
	for _, s := range sites {
		callee := targetOf(s, it.fn)
		tr := translation{a: t.flow(s.caller), call: s.instr, target: callee, sum: t.p.summaries[it.fn]}

		for _, l := range tr.locs(it.loc) {
			next := it
			next.may = next.may || l.may || callee.resolution != Exact

			if it.frame == nil {
				next.depth += crossed(s.caller)
			}

			t.push(item{fn: s.caller, frame: outer, loc: l.loc}, next)
		}
	}
}

// backInto follows a location to the callees of s that store to it.
func (t *tracer) backInto(it reached, a *flow, s *site) {
	for _, callee := range s.targets {
		sum := t.p.summaries[callee.fn]
		if sum == nil {
			continue
		}

		tr := translation{a: a, call: s.instr, target: callee, sum: sum}
		into := func(l loc, may bool) {
			if t.tooDeep(it) {
				return
			}

			next := it
			next.may = next.may || may || callee.resolution != Exact
			next.depth += crossed(it.fn)
			t.push(item{fn: callee.fn, frame: t.into(it.frame, s.instr), loc: l}, next)
		}

		made := slices.SortedFunc(maps.Keys(sum.ordinals), func(a, b *origin) int { return cmp.Compare(sum.ordinals[a], sum.ordinals[b]) })
		for _, o := range made {
			if tr.renamed(o) == it.loc.origin {
				into(loc{o, it.loc.path}, false)
			}
		}

		for _, l := range t.inside(a, s, callee, it.loc) {
			written := slices.ContainsFunc(sum.effects, func(e *effect) bool {
				same, _ := t.same(e.loc, l.loc)
				return e.op == Write && same
			})
			if written {
				into(l.loc, l.may)
			}
		}
	}
}
