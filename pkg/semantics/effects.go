package semantics

import (
	"go/token"
	gotypes "go/types"
	"maps"
	"slices"

	"golang.org/x/tools/go/ssa"
)

// Op is what an effect does to its target.
type Op string

const (
	Read    Op = "read"
	Write   Op = "write"
	Send    Op = "send"
	Receive Op = "receive"
	Close   Op = "close"

	// opEscape and opUnknown are reported apart from the effects.
	opEscape  Op = "escape"
	opUnknown Op = "unknown"
)

// EffectKind is what a read or write goes through.
type EffectKind string

const (
	KindField    EffectKind = "field"
	KindGlobal   EffectKind = "global"
	KindMap      EffectKind = "map"
	KindSlice    EffectKind = "slice"
	KindArray    EffectKind = "array"
	KindPointer  EffectKind = "pointer"
	KindCaptured EffectKind = "captured"
	KindChannel  EffectKind = "channel"
)

// Where a value escapes to, as the kind of an opEscape effect.
const (
	toResult    EffectKind = "result"
	toGlobal    EffectKind = "global"
	toParameter EffectKind = "parameter"
	toCaptured  EffectKind = "captured"
	toChannel   EffectKind = "channel"
	toGoroutine EffectKind = "goroutine"
	toExternal  EffectKind = "external_object"
)

// Why the effects of a call are unknown, as the kind of an opUnknown effect.
const (
	reasonNoBody       EffectKind = "no_body"
	reasonUnresolved   EffectKind = "unresolved"
	reasonOpenDispatch EffectKind = "open_dispatch"
)

// effectKey identifies an effect within a function. loc is the place read or
// written, and for the other operations the value they are given. An opUnknown
// effect without a path is a call that is given nothing of the caller's.
type effectKey struct {
	op         Op
	kind       EffectKind
	loc        loc
	concurrent bool
}

// effect is one effect with the evidence for it.
type effect struct {
	effectKey
	may bool
	at  ssa.Instruction // in this function: the operation, or the call leading to it
	// callee is what the call at runs to have the effect, and next its effect
	// there. Both are nil for an operation of the function itself.
	callee *ssa.Function
	next   *effect
}

// operation returns the effect of the operation e leads to.
func (e *effect) operation() *effect {
	for e.next != nil {
		e = e.next
	}

	return e
}

// valued reports whether loc names a value rather than a place.
func (op Op) valued() bool { return op != Read && op != Write }

// maxEffects bounds the effects told apart for one function. Past it those of
// the fields of a field are taken together.
const maxEffects = 300

// recorder collects the effects of a function whose values are settled.
type recorder struct {
	a   *flow
	sum *summary
	// local holds the reads and writes of objects the function makes itself,
	// which its callers cannot see.
	local []*effect
	index map[effectKey]*effect
}

// record collects what the function does, on top of what is in known.
func (a *flow) record(known *summary) *recorder {
	r := &recorder{a: a, index: make(map[effectKey]*effect), sum: &summary{
		results:   make([]vals, a.fn.Signature.Results().Len()),
		ordinals:  make(map[*origin]int),
		clobbered: make(map[*origin]bool),
	}}
	if known != nil {
		r.start(known)
	}

	for _, b := range a.fn.Blocks {
		for _, instr := range b.Instrs {
			r.instruction(instr)
		}
	}

	for i := range r.sum.results {
		r.sum.results[i] = r.sum.results[i].asAlternatives()
	}

	r.sum.incomplete = r.sum.incomplete || a.incomplete
	r.export()

	return r
}

// start fills in what an earlier round found of a recursive function. Rounds
// that only add to it come to an end.
func (r *recorder) start(known *summary) {
	for i, vs := range known.results {
		r.sum.results[i] = slices.Clone(vs)
	}

	r.sum.effects = slices.Clone(known.effects)
	for _, e := range known.effects {
		r.index[e.effectKey] = e
	}

	r.sum.heap = slices.Clone(known.heap)
	maps.Copy(r.sum.ordinals, known.ordinals)
	maps.Copy(r.sum.clobbered, known.clobbered)
	r.sum.incomplete = known.incomplete
}

// add records e unless it is known already. A certain effect replaces the
// evidence of a potential one; as certain evidence only rests on certain
// evidence, chains never loop.
func (r *recorder) add(e effect) {
	if e.op == Read && e.loc.origin.kind == originUnknown {
		return // tells nothing
	}

	if e.loc.path != nil && r.a.outOfReach(e.loc.origin) {
		e.loc.path = openRoot
		e.may = true
	}

	if r.index[e.effectKey] == nil && len(r.sum.effects) >= maxEffects && e.loc.path != nil && e.loc.path.depth > 0 {
		e.loc.path = r.a.p.paths.widened(e.loc.path)
		e.may = true
	}

	have := r.index[e.effectKey]

	switch {
	case have == nil:
		r.index[e.effectKey] = &e
		r.sum.effects = append(r.sum.effects, &e)
	case have.may && !e.may:
		*have = e
	}
}

func (r *recorder) instruction(instr ssa.Instruction) {
	a := r.a

	switch instr := instr.(type) {
	case *ssa.UnOp:
		switch instr.Op {
		case token.MUL:
			r.reads(a.steps(a.of(instr.X), derefElem(instr.X.Type())), accessKind(instr.X), instr)
		case token.ARROW:
			r.values(Receive, KindChannel, a.of(instr.X), instr)
		}
	case *ssa.Field:
		r.reads(a.steps(a.of(instr.X), fieldElem(instr.X.Type(), instr.Field)), KindField, instr)
	case *ssa.Index:
		if !pointsNowhere(instr.X.Type()) || isAggregate(instr.X.Type()) {
			r.reads(a.steps(a.of(instr.X), indexElem(instr.X.Type())), containerKind(instr.X.Type()), instr)
		}
	case *ssa.Lookup:
		r.reads(a.steps(a.of(instr.X), indexElem(instr.X.Type())), KindMap, instr)
	case *ssa.Next:
		if !instr.IsString {
			r.reads(a.steps(a.of(instr.Iter), indexElem(instr.Iter.(*ssa.Range).X.Type())), KindMap, instr)
		}
	case *ssa.Store:
		locs := a.steps(a.of(instr.Addr), derefElem(instr.Addr.Type()))
		r.writes(locs, accessKind(instr.Addr), instr)
		r.stored(instr.Val, locs, instr)
	case *ssa.MapUpdate:
		locs := a.steps(a.of(instr.Map), indexElem(instr.Map.Type()))
		r.writes(locs, KindMap, instr)
		r.stored(instr.Key, locs, instr)
		r.stored(instr.Value, locs, instr)
	case *ssa.Send:
		r.values(Send, KindChannel, a.of(instr.Chan), instr)
		r.escapes(toChannel, instr.X, instr)
	case *ssa.Select:
		for _, state := range instr.States {
			if state.Dir == gotypes.SendOnly {
				r.values(Send, KindChannel, a.of(state.Chan), instr)
				r.escapes(toChannel, state.Send, instr)

				continue
			}

			r.values(Receive, KindChannel, a.of(state.Chan), instr)
		}
	case *ssa.Return:
		for i, v := range instr.Results {
			r.sum.results[i].addAll(a.of(v), false)
			r.escapes(toResult, v, instr)
		}
	case *ssa.Alloc:
		if instr.Heap {
			r.sum.allocs = append(r.sum.allocs, instr)
		}
	case *ssa.MakeSlice, *ssa.MakeMap, *ssa.MakeChan:
		r.sum.allocs = append(r.sum.allocs, instr)
	case ssa.CallInstruction:
		r.call(instr)
	}
}

// accessKind is what a load or store through addr goes through.
func accessKind(addr ssa.Value) EffectKind {
	switch addr := addr.(type) {
	case *ssa.FieldAddr:
		return KindField
	case *ssa.IndexAddr:
		return containerKind(addr.X.Type())
	case *ssa.Global:
		return KindGlobal
	case *ssa.FreeVar:
		return KindCaptured
	}

	return KindPointer
}

func containerKind(t gotypes.Type) EffectKind {
	switch pointee(t).Underlying().(type) {
	case *gotypes.Map:
		return KindMap
	case *gotypes.Array:
		return KindArray
	}

	return KindSlice
}

// addLocal keeps an access to an object of the function itself.
func (r *recorder) addLocal(e effect) { r.local = append(r.local, &e) }

// reads records reads of locs. Reading a part of a copy the function holds is
// reading that part of what it was copied from.
func (r *recorder) reads(locs []locMay, kind EffectKind, at ssa.Instruction) {
	seen := make(map[loc]bool, len(locs))
	queue := slices.Clone(locs)

	for len(queue) > 0 {
		l := queue[0]
		queue = queue[1:]

		if seen[l.loc] {
			continue
		}

		seen[l.loc] = true

		e := effect{op: Read, kind: kind, loc: l.loc, may: l.may, at: at}
		if !r.a.owns(l.origin) {
			if !isInitGuard(l.origin) {
				r.add(e)
			}

			continue
		}

		r.addLocal(e)

		for _, c := range r.a.covers(l.loc) {
			if len(c.rest) > 0 && c.stores {
				queue = append(queue, r.a.follow(vals{{c.val, c.valMay || c.may || l.may}}, c.rest, false, at, 1)...)
			}
		}
	}
}

func (r *recorder) writes(locs []locMay, kind EffectKind, at ssa.Instruction) {
	for _, l := range locs {
		e := effect{op: Write, kind: kind, loc: l.loc, may: l.may || len(locs) > 1, at: at}

		switch {
		case r.a.owns(l.origin):
			r.addLocal(e)
		case !isInitGuard(l.origin):
			r.add(e)
		}
	}
}

// isInitGuard reports whether o is the variable the SSA builder adds to run a
// package initializer once.
func isInitGuard(o *origin) bool { return o.global != nil && o.global.Name() == "init$guard" }

// values records an operation on each of vs that a caller can see.
func (r *recorder) values(op Op, kind EffectKind, vs vals, at ssa.Instruction) {
	for _, v := range vs {
		e := effect{op: op, kind: kind, loc: v.loc, may: v.may, at: at}
		if r.a.owns(v.origin) {
			r.addLocal(e)
			continue
		}

		r.add(e)
	}
}

// visible calls visit for the objects not made by the function that code given
// vs can reach.
func (r *recorder) visible(vs vals, visit func(loc)) {
	seen := make(map[loc]bool)

	r.a.reach(vs, func(ref ref) {
		if r.a.owns(ref.origin) || ref.origin.kind == originExternal || ref.origin.kind == originUnknown || seen[ref.loc] {
			return
		}

		seen[ref.loc] = true

		visit(ref.loc)
	})
}

// stored records that v escapes when one of locs is visible to callers.
func (r *recorder) stored(v ssa.Value, locs []locMay, at ssa.Instruction) {
	for _, l := range locs {
		if r.a.owns(l.origin) {
			continue
		}

		r.escapes(escapeTo(l.origin), v, at)
	}
}

// escapes records that what v refers to outlives the call by way of to.
func (r *recorder) escapes(to EffectKind, v ssa.Value, at ssa.Instruction) {
	if holdsNoPointer(v) {
		return
	}

	vs := r.a.of(v)

	r.visible(vs, func(l loc) {
		if l.origin.kind == originGlobal {
			return // it is there already
		}

		r.add(effect{op: opEscape, kind: to, loc: l, may: len(vs) > 1 || vs[0].may, at: at})
	})
}

func (r *recorder) call(call ssa.CallInstruction) {
	builtin, ok := call.Common().Value.(*ssa.Builtin)
	if ok {
		r.builtin(call, builtin.Name())
		return
	}

	s := r.a.p.graph.byInstr[call]
	if s == nil {
		return
	}

	if s.mode() == ModeGo {
		for _, arg := range argsOf(s) {
			r.escapes(toGoroutine, arg, call)
		}

		// The function value of a static call of a closure holds what it captures.
		mc, ok := call.Common().Value.(*ssa.MakeClosure)
		if ok {
			r.escapes(toGoroutine, mc, call)
		}
	}

	for _, t := range s.targets {
		sum := r.a.summaryOf(t.fn)
		if sum == nil {
			r.unknown(s, reasonNoBody, t)
			continue
		}

		r.sum.incomplete = r.sum.incomplete || sum.incomplete

		r.through(s, translation{a: r.a, call: call, target: t, sum: sum})
	}

	switch {
	case s.resolution == Unresolved:
		r.unknown(s, reasonUnresolved, target{})
	case s.open:
		r.unknown(s, reasonOpenDispatch, target{})
	}
}

// unknown records that s runs code whose effects are not known.
func (r *recorder) unknown(s *site, reason EffectKind, t target) {
	e := effect{
		op: opUnknown, kind: reason, concurrent: s.mode() == ModeGo,
		may: reason != reasonNoBody || t.resolution != Exact, at: s.instr, callee: t.fn,
	}
	affected := false

	for _, arg := range argsOf(s) {
		if holdsNoPointer(arg) {
			continue
		}

		r.visible(r.a.of(arg), func(l loc) {
			affected = true
			e.loc = l
			r.add(e)
		})
	}

	if !affected {
		e.loc = loc{}
		r.add(e)
	}
}

// through records the effects of the callee of tr in the terms of the caller.
func (r *recorder) through(s *site, tr translation) {
	for _, callee := range tr.sum.effects {
		if callee.op == opEscape && callee.kind == toResult {
			continue // what the caller does with the result says where it goes
		}

		e := effect{effectKey: callee.effectKey, at: s.instr, callee: tr.target.fn, next: callee}
		e.concurrent = e.concurrent || s.mode() == ModeGo
		may := callee.may || tr.uncertain()

		if !callee.op.valued() {
			for _, l := range tr.locs(callee.loc) {
				r.translated(e, l.loc, l.may || may)
			}

			continue
		}

		affected := false

		if callee.loc.path != nil {
			vs := tr.value(val{loc: callee.loc})
			if callee.op != opEscape && callee.op != opUnknown {
				for _, v := range vs {
					r.translated(e, v.loc, v.may || may)
				}

				continue
			}

			r.visible(vs, func(l loc) {
				if callee.op == opEscape && l.origin.kind == originGlobal {
					return
				}

				affected = true
				e.loc, e.may = l, may || len(vs) > 1
				r.add(e)
			})
		}

		if callee.op == opUnknown && !affected {
			e.loc, e.may = loc{}, may
			r.add(e)
		}
	}
}

// translated adds e of a callee at l, a place of this function.
func (r *recorder) translated(e effect, l loc, may bool) {
	e.loc, e.may = l, may

	switch {
	case r.a.owns(l.origin):
		r.addLocal(e)
	case e.op == Read && l.origin.kind == originExternal && l.origin.site.Parent() != r.a.fn:
		// A read of what unknown code returned to a callee tells callers nothing.
	default:
		r.add(e)
	}
}

func (r *recorder) builtin(call ssa.CallInstruction, name string) {
	a, args := r.a, call.Common().Args

	switch name {
	case "append":
		// The appended elements may fit in the array of the slice.
		locs := a.steps(a.of(args[0]), indexElem(args[0].Type()))
		for i := range locs {
			locs[i].may = true
		}

		r.writes(locs, KindSlice, call)

		if len(args) > 1 {
			r.spread(args[1], locs, call)
		}
	case "copy":
		locs := a.steps(a.of(args[0]), indexElem(args[0].Type()))
		r.writes(locs, KindSlice, call)
		r.spread(args[1], locs, call)
	case "delete", "clear":
		r.writes(a.steps(a.of(args[0]), indexElem(args[0].Type())), containerKind(args[0].Type()), call)
	case "close":
		r.values(Close, KindChannel, a.of(args[0]), call)
	}
}

// spread records that the elements of the slice v are read and stored to locs.
func (r *recorder) spread(v ssa.Value, locs []locMay, at ssa.CallInstruction) {
	_, slice := v.Type().Underlying().(*gotypes.Slice)
	if !slice {
		return // a string
	}

	r.reads(r.a.steps(r.a.of(v), indexElem(v.Type())), KindSlice, at)

	elemType := v.Type().Underlying().(*gotypes.Slice).Elem()
	if pointsNowhere(elemType) {
		return
	}

	held := r.a.load(r.a.of(v), indexElem(v.Type()), at)

	for _, l := range locs {
		if r.a.owns(l.origin) {
			continue
		}

		r.visible(held, func(from loc) {
			if from.origin.kind != originGlobal {
				r.add(effect{op: opEscape, kind: escapeTo(l.origin), loc: from, may: true, at: at})
			}
		})
	}
}

func escapeTo(o *origin) EffectKind {
	switch o.kind {
	case originGlobal:
		return toGlobal
	case originParam:
		return toParameter
	case originCapture, originAlloc:
		return toCaptured
	}

	return toExternal
}
