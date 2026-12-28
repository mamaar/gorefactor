package semantics

import (
	"cmp"
	"context"
	"fmt"
	"go/token"
	"slices"

	"golang.org/x/tools/go/ssa"
)

// SharedQuery asks for state that several parts of the workspace can change.
type SharedQuery struct {
	Scope []string // as in CallGraphQuery, of the functions looked at
	Limit int      // most entries of each kind, and mutations of one, to return; 0 for all
}

// SharedState holds the state more than one function or goroutine can reach
// and at least one changes. Locks are not taken into account.
type SharedState struct {
	Globals    []SharedGlobal `json:"globals,omitempty"`
	Goroutines []SharedObject `json:"goroutines,omitempty"`
	Held       []HeldObject   `json:"held,omitempty"`
	Truncated  bool           `json:"truncated,omitempty"`
}

// SharedAccess is a read or write of shared state. Function holds the position.
type SharedAccess struct {
	Op         Op        `json:"op"`
	Function   string    `json:"function"`
	Certainty  Certainty `json:"certainty"`
	Concurrent bool      `json:"concurrent,omitempty"` // in the goroutine started
	Position
}

// SharedGlobal is a variable, or what it leads to, changed after the package
// is initialized.
type SharedGlobal struct {
	Name string `json:"name"`
	Position
	Accesses []SharedAccess `json:"accesses"`
}

// SharedObject is an object, or a part of one, used by a goroutine and by the
// function that starts it, or by several of the goroutines it starts.
type SharedObject struct {
	Function string `json:"function"`
	Object   string `json:"object"`
	Position        // of the go statement
	// Accesses holds the potentially simultaneous ones, at least one a write.
	Accesses []SharedAccess `json:"accesses"`
}

// HeldObject is an object that a function stores in several fields, and that
// is changed through one of them.
type HeldObject struct {
	Function  string     `json:"function"`
	Object    string     `json:"object"`
	Holders   []Holder   `json:"holders"`
	Mutations []Mutation `json:"mutations"`
}

// Holder is a field an object is stored in.
type Holder struct {
	Field     string    `json:"field"`
	Certainty Certainty `json:"certainty"`
	Position
}

// SharedState finds the state functions in scope share.
func (p *Program) SharedState(ctx context.Context, q SharedQuery) (_ *SharedState, err error) {
	p.lock(ctx)
	defer p.unlock(&err)

	err = p.checkScope(q.Scope)
	if err != nil {
		return nil, err
	}

	s := &sharing{p: p, out: &SharedState{}, globals: make(map[string]*SharedGlobal), changes: make(map[string][]Mutation), changed: make(map[string]bool), setup: p.setupFunctions()}

	for _, fn := range p.funcs {
		if len(fn.Blocks) == 0 || isWrapper(fn) || !p.isInside(fn) || !inScope(q.Scope, packageOf(fn)) {
			continue
		}

		a := p.flowOf(fn)
		effects := slices.DeleteFunc(a.everything(), func(e *effect) bool { return e.op.valued() })

		s.global(fn, effects)
		s.goroutines(a, effects)
		s.held(a)
		s.change(fn, effects)
	}

	return s.finish(q.Limit), nil
}

type sharing struct {
	p       *Program
	out     *SharedState
	globals map[string]*SharedGlobal
	// changes holds the writes through each field that points to an object, and
	// changed what identifies those already there.
	changes map[string][]Mutation
	changed map[string]bool
	setup   map[string]bool
}

// setupFunctions returns the ids of the functions that only run while packages
// are initialized.
func (p *Program) setupFunctions() map[string]bool {
	p.sites()

	setup := make(map[string]bool)

	inSetup := func(id string) bool {
		fn := p.byID[id][0]
		if fn.Parent() == nil && fn.Signature.Recv() == nil && id == packageOf(fn)+".init" {
			return true
		}

		sites := p.graph.callers[id]

		return len(sites) > 0 && (fn.Parent() != nil || !token.IsExported(fn.Name())) && !slices.ContainsFunc(sites, func(s *site) bool {
			return s.resolution != Exact || s.mode() == ModeGo || !setup[p.ids[s.caller]]
		})
	}

	for grown := true; grown; {
		grown = false

		for id := range p.byID {
			if !setup[id] && inSetup(id) {
				setup[id], grown = true, true
			}
		}
	}

	return setup
}

func (s *sharing) access(e *effect) SharedAccess {
	at, _ := s.p.evidence(e)

	return SharedAccess{Op: e.op, Function: s.p.idFor(e.operation().at.Parent()), Certainty: certainty(e.may), Concurrent: e.concurrent, Position: at}
}

// global notes the uses fn itself makes of global variables. A callee that is
// given one uses it as a parameter, and that counts for fn.
func (s *sharing) global(fn *ssa.Function, effects []*effect) {
	if s.setup[s.p.idFor(fn)] {
		return
	}

	for _, e := range effects {
		if e.loc.origin.kind != originGlobal || e.next != nil && e.next.loc.origin == e.loc.origin {
			continue
		}

		g := e.loc.origin.global
		if !s.p.inside[g.Pkg.Pkg.Path()] {
			continue
		}

		name := g.Pkg.Pkg.Path() + "." + g.Name()

		have := s.globals[name]
		if have == nil {
			have = &SharedGlobal{Name: name, Position: s.p.position(g.Pos())}
			s.globals[name] = have
		}

		have.Accesses = append(have.Accesses, s.access(e))
	}
}

// goroutines notes what the goroutines a function starts, itself or in a
// callee, have in common with it or with each other.
func (s *sharing) goroutines(a *flow, effects []*effect) {
	started := make(map[ssa.Instruction][]*effect)

	var starts []ssa.Instruction

	for _, e := range effects {
		if e.concurrent && s.p.nameable(e.loc, a.fn) && outlivesCallees(e) {
			if started[e.at] == nil {
				starts = append(starts, e.at)
			}

			started[e.at] = append(started[e.at], e)
		}
	}

	for _, start := range starts {
		repeats := canFollow(start.Block(), start.Block())
		groups := make(map[loc][]*effect)

		var places []loc

		for _, e := range started[start] {
			ownEachTime := repeats && madeBy(e.loc.origin, a.fn) && canFollow(start.Block(), e.loc.origin.site.Block())
			if ownEachTime {
				continue
			}

			if groups[e.loc] == nil {
				places = append(places, e.loc)
			}

			groups[e.loc] = append(groups[e.loc], e)
		}

		for _, l := range places {
			inside := groups[l]
			all := slices.Clone(inside)

			for _, e := range effects {
				if e.at != start && s.p.overlap(e.loc, l) && canRunAfter(a, start, e.at) {
					all = append(all, e)
				}
			}

			writes := func(e *effect) bool { return e.op == Write }
			if !slices.ContainsFunc(all, writes) || len(all) == len(inside) && (!repeats || !slices.ContainsFunc(inside, writes)) {
				continue
			}

			found := SharedObject{Function: s.p.idFor(a.fn), Object: s.p.name(a.fn, l, false), Position: s.p.position(positionOf(start))}
			for _, e := range all {
				found.Accesses = append(found.Accesses, s.access(e))
			}

			found.Accesses = sortAccesses(found.Accesses)
			s.out.Goroutines = append(s.out.Goroutines, found)
		}
	}
}

// nameable reports whether l is an object fn has a name for, rather than one
// of those its callees make, of another module, or any of several.
func (p *Program) nameable(l loc, fn *ssa.Function) bool {
	switch l.origin.kind {
	case originAlloc, originExternal:
		return l.origin.site.Parent() == fn && !l.path.open
	case originGlobal:
		return p.inside[l.origin.global.Pkg.Pkg.Path()] && !l.path.open
	case originUnknown:
		return false
	}

	return !l.path.open
}

// outlivesCallees reports whether the goroutine that has the effect e may still
// run when the callee that starts it returns.
func outlivesCallees(e *effect) bool {
	for e = e.next; e != nil && e.concurrent; e = e.next {
		if waits(e.at.Parent()) {
			return false
		}
	}

	return true
}

// waits reports whether fn waits for a goroutine: for a group of them, or to
// receive something. It is not checked that this is the one fn starts.
func waits(fn *ssa.Function) bool {
	return slices.ContainsFunc(fn.Blocks, func(b *ssa.BasicBlock) bool {
		return slices.ContainsFunc(b.Instrs, func(instr ssa.Instruction) bool {
			switch instr := instr.(type) {
			case *ssa.UnOp:
				return instr.Op == token.ARROW
			case *ssa.Select:
				return true
			case ssa.CallInstruction:
				callee := instr.Common().StaticCallee()
				return callee != nil && callee.Name() == "Wait"
			}

			return false
		})
	})
}

// overlap reports whether x and y are the same place or one is held in place
// by the other. A place without steps is all its pointer leads to.
func (p *Program) overlap(x, y loc) bool {
	if x.origin != y.origin {
		return false
	}

	within := func(x, y loc) bool {
		rest, under := whole(x.path).under(whole(y.path))
		if !under || len(rest) == 0 {
			return under
		}

		return (y.aggregate() || whole(y.path) != y.path || y.path.parent == nil) &&
			!slices.ContainsFunc(rest[:len(rest)-1], func(e elem) bool { return !e.aggregate })
	}

	return within(x, y) || within(y, x)
}

// canFollow reports whether to can run after from has.
func canFollow(from, to *ssa.BasicBlock) bool {
	seen := make(map[*ssa.BasicBlock]bool)
	stack := slices.Clone(from.Succs)

	for len(stack) > 0 {
		b := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		if b == to {
			return true
		}

		if !seen[b] {
			seen[b] = true
			stack = append(stack, b.Succs...)
		}
	}

	return false
}

func canRunAfter(a *flow, start, at ssa.Instruction) bool {
	_, deferred := at.(*ssa.Defer)
	if deferred {
		return true // when the function returns
	}

	return start.Block() == at.Block() && a.precedes(start, at) || canFollow(start.Block(), at.Block())
}

// held notes the objects stored in several places, by more than one statement
// of the function: what a single call does shows in the function it calls.
func (s *sharing) held(a *flow) {
	type place struct {
		object, holder loc
	}

	holders := make(map[loc][]Holder)
	at := make(map[loc]map[ssa.Instruction]bool)
	seen := make(map[place]bool)

	var order []loc

	for _, o := range a.origins {
		for _, c := range a.cells[o] {
			field := whole(c.loc.path).elem
			if !c.stores || c.flat || field.kind != elemField || field.owner == nil || c.loc.path.open || seen[place{c.val.loc, c.loc}] || !c.val.isOneObject() || !c.val.pointsToObject(c) {
				continue
			}

			seen[place{c.val.loc, c.loc}] = true

			if holders[c.val.loc] == nil {
				order = append(order, c.val.loc)
				at[c.val.loc] = make(map[ssa.Instruction]bool)
			}

			at[c.val.loc][c.at] = true

			holders[c.val.loc] = append(holders[c.val.loc], Holder{
				Field: fieldName(field), Certainty: certainty(c.may || c.valMay), Position: s.p.position(positionOf(c.at)),
			})
		}
	}

	for _, l := range order {
		all := holders[l]
		if len(at[l]) < 2 || len(all) < 2 {
			continue
		}

		slices.SortFunc(all, func(a, b Holder) int {
			return cmp.Or(cmp.Compare(a.Field, b.Field), comparePositions(a.Position, b.Position))
		})
		s.out.Held = append(s.out.Held, HeldObject{Function: s.p.idFor(a.fn), Object: s.p.name(a.fn, l, false), Holders: all})
	}
}

// isOneObject reports whether l stands for a single object, not for any of
// several.
func (l loc) isOneObject() bool {
	return l.origin.kind != originUnknown && !l.path.open && !l.path.hasIndex()
}

// pointsToObject reports whether r, stored by c, leads to an object rather
// than holding one in place.
func (r ref) pointsToObject(c *cell) bool { return !c.aggregate && (r.addr || !r.aggregate()) }

func fieldName(e elem) string { return typeName(e.owner.Type()) + "." + e.field.Name() }

// change notes the writes of fn through a field that points to an object.
func (s *sharing) change(fn *ssa.Function, effects []*effect) {
	for _, e := range effects {
		if e.op != Write {
			continue
		}

		elems := e.loc.path.elems()
		for i, step := range elems {
			if step.kind != elemField || step.owner == nil || step.aggregate || i == len(elems)-1 && !e.loc.path.open {
				continue
			}

			name := fieldName(step)

			if e.next != nil && slices.ContainsFunc(e.next.loc.path.elems(), func(x elem) bool { return x.field == step.field }) {
				continue
			}

			m := Mutation{Function: s.p.idFor(fn), Field: name, Effect: s.p.render(fn, e), Fresh: madeBy(e.loc.origin, fn)}

			key := fmt.Sprint(name, " ", m.Function, " ", m.Target, " ", m.Position)
			if !s.changed[key] {
				s.changed[key] = true
				s.changes[name] = append(s.changes[name], m)
			}
		}
	}
}

func (s *sharing) finish(limit int) *SharedState {
	out := s.out

	for _, g := range s.globals {
		if slices.ContainsFunc(g.Accesses, func(a SharedAccess) bool { return a.Op == Write }) {
			g.Accesses = sortAccesses(g.Accesses)
			out.Globals = append(out.Globals, *g)
		}
	}

	slices.SortFunc(out.Globals, func(a, b SharedGlobal) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortStableFunc(out.Goroutines, func(a, b SharedObject) int {
		return cmp.Or(cmp.Compare(a.Function, b.Function), comparePositions(a.Position, b.Position), cmp.Compare(a.Object, b.Object))
	})

	// A function in several copies, with and without tests, is found in each.
	out.Goroutines = slices.CompactFunc(out.Goroutines, func(a, b SharedObject) bool {
		return a.Function == b.Function && a.Position == b.Position && a.Object == b.Object
	})

	for i := range out.Held {
		h := &out.Held[i]

		var last string
		for _, holder := range h.Holders {
			if holder.Field != last {
				h.Mutations = append(h.Mutations, s.changes[holder.Field]...)
			}

			last = holder.Field
		}

		if limit > 0 && len(h.Mutations) > limit {
			out.Truncated = true
			h.Mutations = h.Mutations[:limit]
		}
	}

	out.Held = slices.DeleteFunc(out.Held, func(h HeldObject) bool { return len(h.Mutations) == 0 })
	slices.SortStableFunc(out.Held, func(a, b HeldObject) int {
		return cmp.Or(cmp.Compare(a.Function, b.Function), cmp.Compare(a.Object, b.Object))
	})
	out.Held = slices.CompactFunc(out.Held, func(a, b HeldObject) bool { return a.Function == b.Function && a.Object == b.Object })

	if limit > 0 {
		out.Truncated = out.Truncated || max(len(out.Globals), len(out.Goroutines), len(out.Held)) > limit
		out.Globals = out.Globals[:min(limit, len(out.Globals))]
		out.Goroutines = out.Goroutines[:min(limit, len(out.Goroutines))]
		out.Held = out.Held[:min(limit, len(out.Held))]
	}

	return out
}

// sortAccesses orders accesses by place and drops repeated ones.
func sortAccesses(all []SharedAccess) []SharedAccess {
	slices.SortFunc(all, func(a, b SharedAccess) int {
		return cmp.Or(compareBools(b.Concurrent, a.Concurrent), comparePositions(a.Position, b.Position), cmp.Compare(a.Op, b.Op), cmp.Compare(a.Certainty, b.Certainty))
	})

	return slices.CompactFunc(all, func(a, b SharedAccess) bool {
		return a.Op == b.Op && a.Position == b.Position && a.Concurrent == b.Concurrent
	})
}
