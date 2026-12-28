package semantics

import (
	"cmp"
	"context"
	"fmt"
	"go/token"
	gotypes "go/types"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// Certainty is how much is known of a fact.
type Certainty string

const (
	// Proven facts hold whenever the code at their position runs.
	Proven Certainty = "proven"
	// Possible facts are one of several possibilities, or rest on one.
	Possible Certainty = "potential"
)

func certainty(may bool) Certainty {
	if may {
		return Possible
	}

	return Proven
}

// Summary is what a function does, its callees included, in terms of its
// parameters, the variables it captures and global variables.
//
// A target is an access path such as parameter[0].Items[*].Price, where [*] is
// any element, a leading * the whole a pointer points to, and a trailing ...
// stands for any fields that follow. The instances of a generic function are
// reported as one.
type Summary struct {
	Function string `json:"function"`
	Position
	Parameters []Parameter `json:"parameters,omitempty"`
	// Captures names the variables a closure captures.
	Captures []string   `json:"captures,omitempty"`
	Calls    CallCounts `json:"calls"`
	Effects  []Effect   `json:"effects"`
	// Allocations lists the objects the function itself allocates.
	Allocations []Allocation `json:"allocations,omitempty"`
	Returns     []Return     `json:"returns,omitempty"`
	// Escapes lists the values of the caller that outlive the call.
	Escapes []Escape `json:"escapes,omitempty"`
	// Unknown lists what is handed to code whose effects are not known.
	Unknown []UnknownEffect `json:"unknown,omitempty"`
	// Incomplete is set when a bound of the analysis cut off effects.
	Incomplete bool `json:"incomplete,omitempty"`
}

// Parameter is a parameter, or the receiver, with what is done to it.
type Parameter struct {
	Name     string `json:"name"` // as in targets
	Variable string `json:"variable,omitempty"`
	Type     string `json:"type"`
	// Read and Written hold the targets under the parameter.
	Read    []string `json:"read,omitempty"`
	Written []string `json:"written,omitempty"`
	// Unused is set when no code refers to the parameter.
	Unused bool `json:"unused,omitempty"`
}

// CallCounts measures the calls below a function. Potential callees count.
type CallCounts struct {
	Direct     int `json:"direct"`     // functions it calls
	Transitive int `json:"transitive"` // functions reached
	// MaxDepth is the longest chain of calls below it, a recursive group
	// counting once.
	MaxDepth int `json:"max_depth"`
	// RecursiveWith holds the functions of its recursive group.
	RecursiveWith []string `json:"recursive_with,omitempty"`
}

// Effect is a read, a write or a channel operation. Its position is that of
// the operation, in the last function of Chain or in the function itself.
type Effect struct {
	Op        Op         `json:"op"`
	Kind      EffectKind `json:"kind"`
	Target    string     `json:"target"`
	Certainty Certainty  `json:"certainty"`
	// Concurrent is set when it happens in another goroutine.
	Concurrent bool `json:"concurrent,omitempty"`
	Position
	// Chain holds the calls leading to the operation.
	Chain []ChainCall `json:"chain,omitempty"`
}

// ChainCall is one call on the way to an operation.
type ChainCall struct {
	Callee string `json:"callee"`
	Position
}

// Allocation is a place that allocates an object.
type Allocation struct {
	Type string `json:"type"`
	Position
}

// Return tells where the values of one result come from.
type Return struct {
	Result  int      `json:"result"`
	Origins []Origin `json:"origins"`
}

// Origin is where a value comes from. Constants, nil and computed values have none.
type Origin struct {
	Value     string    `json:"value"`
	Certainty Certainty `json:"certainty"`
}

// Escape is a value of the caller that stays reachable after the call.
type Escape struct {
	Value     string     `json:"value"`
	To        EffectKind `json:"to"`
	Certainty Certainty  `json:"certainty"`
	Position
	Chain []ChainCall `json:"chain,omitempty"`
}

// UnknownEffect is a call whose effects are not known. All such calls of the
// function itself are listed, and of those further down one per target.
type UnknownEffect struct {
	// Reason is no_body for code outside the workspace or that could not be
	// analysed, unresolved for a call without a known callee, and
	// open_dispatch for one that may run others than the known callees.
	Reason EffectKind `json:"reason"`
	Callee string     `json:"callee"`
	// Target is what the code is given, empty when nothing the caller can see.
	Target     string `json:"target,omitempty"`
	Concurrent bool   `json:"concurrent,omitempty"`
	Position
	Chain []ChainCall `json:"chain,omitempty"`
}

// Summary returns the summary of the function symbol means. See [CallGraphQuery]
// for symbol and pkg.
func (p *Program) Summary(ctx context.Context, symbol, pkg string) (_ *Summary, err error) {
	p.lock(ctx)
	defer p.unlock(&err)

	id, err := p.resolve(symbol, pkg)
	if err != nil {
		return nil, err
	}

	if !p.hasBody(id) {
		return nil, fmt.Errorf("%s has no body to analyse", id)
	}

	p.summarize(p.byID[id])

	fn := p.byID[id][0]
	out := &Summary{Function: id, Position: p.position(fn.Pos()), Calls: p.callCounts(id), Effects: []Effect{}}

	for _, v := range fn.FreeVars {
		out.Captures = append(out.Captures, v.Name())
	}

	b := summaryBuilder{p: p, out: out, effects: make(map[string]int), escapes: make(map[string]int), unknown: make(map[string]bool), returns: make(map[int]map[string]Certainty), proven: make(map[string]int)}
	for _, fn := range p.byID[id] {
		if p.summaries[fn] != nil {
			b.instances++
			b.add(fn, p.summaries[fn])
		}
	}

	b.finish(fn)

	return out, nil
}

// summaryBuilder merges the summaries of the functions of one id.
type summaryBuilder struct {
	p       *Program
	out     *Summary
	effects map[string]int // place in out.Effects, by what tells them apart
	escapes map[string]int
	unknown map[string]bool
	returns map[int]map[string]Certainty
	// proven counts the functions that are certain to have an effect, escape
	// or result. What only some of the instances have is potential.
	proven    map[string]int
	instances int
}

func (b *summaryBuilder) certaintyOf(key string) Certainty {
	return certainty(b.proven[key] < b.instances)
}

func (b *summaryBuilder) add(fn *ssa.Function, sum *summary) {
	b.out.Incomplete = b.out.Incomplete || sum.incomplete
	proven := make(map[string]bool)

	for _, e := range sum.effects {
		switch e.op {
		case opCopy:
		case opEscape:
			key := b.escape(fn, e)
			proven[key] = proven[key] || !e.may
		case opUnknown:
			b.unknownEffect(fn, e)
		default:
			key := b.effect(fn, e)
			proven[key] = proven[key] || !e.may
		}
	}

	for _, instr := range sum.allocs {
		b.out.Allocations = append(b.out.Allocations, Allocation{Type: typeName(allocated(instr)), Position: b.p.position(instr.Pos())})
	}

	for i, vs := range sum.results {
		for _, v := range vs {
			if b.returns[i] == nil {
				b.returns[i] = make(map[string]Certainty)
			}

			name := b.p.name(fn, v.loc, v.addr)
			if b.returns[i][name] != Possible {
				b.returns[i][name] = certainty(v.may)
			}

			proven[resultKey(i, name)] = b.returns[i][name] == Proven
		}
	}

	for key, ok := range proven {
		if ok {
			b.proven[key]++
		}
	}
}

func resultKey(i int, name string) string { return fmt.Sprint("result ", i, " ", name) }

// effect adds e and returns the key it is known by, as escape does.
func (b *summaryBuilder) effect(fn *ssa.Function, e *effect) string {
	out := b.p.render(fn, e)
	key := fmt.Sprint(out.Op, " ", out.Target, " ", out.Concurrent)

	i, ok := b.effects[key]
	if !ok {
		b.effects[key] = len(b.out.Effects)
		b.out.Effects = append(b.out.Effects, out)

		return key
	}

	if b.out.Effects[i].Certainty == Possible && out.Certainty == Proven {
		b.out.Effects[i] = out
	}

	return key
}

// render returns what is reported of e, an effect of fn.
func (p *Program) render(fn *ssa.Function, e *effect) Effect {
	at, chain := p.evidence(e)

	return Effect{Op: e.op, Kind: e.kind, Target: p.name(fn, e.loc, false), Certainty: certainty(e.may), Concurrent: e.concurrent, Position: at, Chain: chain}
}

func (b *summaryBuilder) escape(fn *ssa.Function, e *effect) string {
	at, chain := b.p.evidence(e)
	out := Escape{Value: b.p.name(fn, e.loc, false), To: e.kind, Certainty: certainty(e.may), Position: at, Chain: chain}
	key := fmt.Sprint("escape ", out.Value, " ", out.To)

	i, ok := b.escapes[key]
	if !ok {
		b.escapes[key] = len(b.out.Escapes)
		b.out.Escapes = append(b.out.Escapes, out)

		return key
	}

	if b.out.Escapes[i].Certainty == Possible && out.Certainty == Proven {
		b.out.Escapes[i] = out
	}

	return key
}

func (b *summaryBuilder) unknownEffect(fn *ssa.Function, e *effect) {
	at, chain := b.p.evidence(e)
	op := e.operation()
	out := UnknownEffect{Reason: e.kind, Callee: b.p.unknownCallee(op), Concurrent: e.concurrent, Position: at, Chain: chain}

	if e.loc.path != nil {
		out.Target = b.p.name(fn, e.loc, false)
	}

	key := fmt.Sprint(out.Reason, " ", out.Callee, " ", out.Target, " ", out.Concurrent)
	if !b.unknown[key] {
		b.unknown[key] = true
		b.out.Unknown = append(b.out.Unknown, out)
	}
}

func (p *Program) unknownCallee(op *effect) string {
	if op.callee != nil {
		return p.idFor(op.callee)
	}

	return calledName(p.graph.byInstr[op.at.(ssa.CallInstruction)])
}

func (b *summaryBuilder) finish(fn *ssa.Function) {
	out := b.out

	for key, i := range b.effects {
		out.Effects[i].Certainty = b.certaintyOf(key)
	}

	for key, i := range b.escapes {
		out.Escapes[i].Certainty = b.certaintyOf(key)
	}

	for i := range fn.Signature.Results().Len() {
		var origins []Origin
		for name := range b.returns[i] {
			origins = append(origins, Origin{name, b.certaintyOf(resultKey(i, name))})
		}

		slices.SortFunc(origins, func(a, b Origin) int { return cmp.Compare(a.Value, b.Value) })

		if origins != nil {
			out.Returns = append(out.Returns, Return{Result: i, Origins: origins})
		}
	}

	slices.SortFunc(out.Effects, func(a, b Effect) int {
		return cmp.Or(cmp.Compare(a.Target, b.Target), cmp.Compare(a.Op, b.Op), compareBools(a.Concurrent, b.Concurrent))
	})
	slices.SortFunc(out.Escapes, func(a, b Escape) int { return cmp.Or(cmp.Compare(a.Value, b.Value), cmp.Compare(a.To, b.To)) })
	slices.SortFunc(out.Unknown, func(a, b UnknownEffect) int {
		return cmp.Or(cmp.Compare(a.Target, b.Target), cmp.Compare(a.Reason, b.Reason), cmp.Compare(a.Callee, b.Callee), compareBools(a.Concurrent, b.Concurrent))
	})
	slices.SortFunc(out.Allocations, func(a, b Allocation) int {
		return cmp.Or(comparePositions(a.Position, b.Position), cmp.Compare(a.Type, b.Type))
	})
	out.Allocations = slices.Compact(out.Allocations)

	for i, param := range fn.Params {
		out.Parameters = append(out.Parameters, b.parameter(fn, i, param))
	}
}

func (b *summaryBuilder) parameter(fn *ssa.Function, i int, param *ssa.Parameter) Parameter {
	name := paramName(fn, i)
	out := Parameter{Name: name, Variable: param.Name(), Type: typeName(param.Type()), Unused: param.Referrers() == nil || len(*param.Referrers()) == 0}

	for _, e := range b.out.Effects {
		rest, ok := strings.CutPrefix(strings.TrimLeft(e.Target, "(*"), name)
		if !ok || rest != "" && !strings.ContainsAny(rest[:1], ".[)") {
			continue
		}

		switch e.Op {
		case Read:
			out.Read = appendNew(out.Read, e.Target)
		case Write:
			out.Written = appendNew(out.Written, e.Target)
		}
	}

	return out
}

func appendNew(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}

	return append(list, s)
}

func compareBools(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}

	return 1
}

// evidence returns where the operation of e is and the calls leading there.
func (p *Program) evidence(e *effect) (Position, []ChainCall) {
	var chain []ChainCall

	for ; e.next != nil; e = e.next {
		if !isWrapper(e.callee) {
			chain = append(chain, ChainCall{Callee: p.idFor(e.callee), Position: p.position(positionOf(e.at))})
		}
	}

	return p.position(positionOf(e.at)), chain
}

// positionOf returns the position of instr, or for one implicit in the source
// that of the instruction it is there for.
func positionOf(instr ssa.Instruction) token.Pos {
	call, ok := instr.(ssa.CallInstruction)
	if ok && call.Common().Pos().IsValid() {
		return call.Common().Pos()
	}

	if instr.Pos().IsValid() {
		return instr.Pos()
	}

	switch instr := instr.(type) {
	case *ssa.MakeClosure:
		return instr.Fn.Pos()
	case *ssa.Store:
		if instr.Addr.Pos().IsValid() {
			return instr.Addr.Pos() // of a parameter kept in memory
		}
	}

	rest := instr.Block().Instrs
	for _, next := range rest[slices.Index(rest, instr):] {
		if next.Pos().IsValid() {
			return next.Pos()
		}
	}

	return instr.Parent().Pos()
}

func paramName(fn *ssa.Function, i int) string {
	// A method expression takes the receiver first.
	if fn.Signature.Recv() == nil && !strings.HasPrefix(fn.Synthetic, "thunk for") {
		return "parameter[" + strconv.Itoa(i) + "]"
	}

	if i == 0 {
		return "receiver"
	}

	return "parameter[" + strconv.Itoa(i-1) + "]"
}

// name spells l as seen from fn. With addr it is the address that is named.
func (p *Program) name(fn *ssa.Function, l loc, addr bool) string {
	name := ""
	at := l.path

	switch o := l.origin; o.kind {
	case originParam:
		name = paramName(fn, o.index)
	case originCapture:
		name = "captured " + fn.FreeVars[o.index].Name()
		// A closure captures a variable by its address.
		elems := p.paths.closed(at).elems()
		if len(elems) > 0 && elems[0].kind == elemDeref {
			at = rootPath
			for _, e := range elems[1:] {
				at = p.paths.add(at, e)
			}

			if l.path.open {
				at = p.paths.opened(at)
			}
		}
	case originGlobal:
		name = o.global.Pkg.Pkg.Path() + "." + o.global.Name()
	case originAlloc:
		return p.nameObject(l)
	case originExternal:
		name = "result of " + p.calleeName(o.site) + " at " + p.short(o.site)
	case originUnknown:
		name = "unknown object"
	}

	name = at.render(name)
	if addr && l.path.parent != nil {
		return "&" + name
	}

	return name
}

// nameObject names l, a place in an object the program makes.
func (p *Program) nameObject(l loc) string {
	call, ok := l.origin.site.(ssa.CallInstruction)
	if !ok {
		return l.path.render("allocation of " + typeName(allocated(l.origin.site)) + " at " + p.short(l.origin.site))
	}

	return l.path.render("object made by " + p.calleeName(call) + " at " + p.short(call))
}

func (p *Program) calleeName(instr ssa.Instruction) string {
	call := instr.(ssa.CallInstruction)

	builtin, ok := call.Common().Value.(*ssa.Builtin)
	if ok {
		return builtin.Name()
	}

	s := p.graph.byInstr[call]
	if len(s.targets) == 1 {
		return p.idFor(s.targets[0].fn)
	}

	return calledName(s)
}

func (p *Program) short(instr ssa.Instruction) string {
	at := p.position(positionOf(instr))
	return filepath.Base(at.File) + ":" + strconv.Itoa(at.Line)
}

func allocated(instr ssa.Instruction) gotypes.Type {
	v := instr.(ssa.Value)

	alloc, ok := v.(*ssa.Alloc)
	if ok {
		return pointee(alloc.Type())
	}

	return v.Type()
}

func typeName(t gotypes.Type) string { return gotypes.TypeString(t, nil) }
