package semantics

import (
	"cmp"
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
func (p *Program) SharedState(q SharedQuery) (*SharedState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	err := p.checkScope(q.Scope)
	if err != nil {
		return nil, err
	}

	s := &sharing{p: p, out: &SharedState{}, globals: make(map[*ssa.Global]*SharedGlobal), changes: make(map[string][]Mutation)}

	for _, fn := range p.funcs {
		if len(fn.Blocks) == 0 || isWrapper(fn) || !p.isInside(fn) || !inScope(q.Scope, packageOf(fn)) {
			continue
		}

		r := p.flowOf(fn).record(nil)
		effects := slices.Concat(r.sum.effects, r.local)

		s.global(fn, effects)
		s.goroutines(r, effects)
		s.held(r)
		s.changed(fn, effects)
	}

	return s.finish(q.Limit), nil
}

type sharing struct {
	p       *Program
	out     *SharedState
	globals map[*ssa.Global]*SharedGlobal
	// changes holds the writes through each field that points to an object.
	changes map[string][]Mutation
}

func (s *sharing) access(e *effect) SharedAccess {
	at, _ := s.p.evidence(e)

	return SharedAccess{Op: e.op, Function: s.p.idFor(e.operation().at.Parent()), Certainty: certainty(e.may), Concurrent: e.concurrent, Position: at}
}

// global notes the uses fn itself makes of global variables. A callee that is
// given one uses it as a parameter, and that counts for fn.
func (s *sharing) global(fn *ssa.Function, effects []*effect) {
	if isInitializer(fn) {
		return
	}

	for _, e := range effects {
		if e.op.valued() || e.loc.origin.kind != originGlobal || e.next != nil && e.next.loc.origin == e.loc.origin {
			continue
		}

		g := e.loc.origin.global
		if !s.p.inside[g.Pkg.Pkg.Path()] {
			continue
		}

		have := s.globals[g]
		if have == nil {
			have = &SharedGlobal{Name: g.Pkg.Pkg.Path() + "." + g.Name(), Position: s.p.position(g.Pos())}
			s.globals[g] = have
		}

		have.Accesses = append(have.Accesses, s.access(e))
	}
}

// goroutines notes what the goroutines a function starts have in common with
// it, or with each other.
func (s *sharing) goroutines(r *recorder, effects []*effect) {
	fn := r.a.fn

	for instr := range r.a.instructions() {
		start, ok := instr.(*ssa.Go)
		if !ok {
			continue
		}

		repeats := canFollow(start.Block(), start.Block())
		groups := make(map[string][]*effect)

		for _, e := range effects {
			if e.at != start || e.op.valued() || repeats && madeBy(e.loc.origin, fn) && canFollow(start.Block(), e.loc.origin.site.Block()) {
				continue
			}

			name := s.p.name(fn, e.loc, false)
			groups[name] = append(groups[name], e)
		}

		for name, inside := range groups {
			l := inside[0].loc

			all := slices.Clone(inside)

			for _, e := range effects {
				if e.at != start && !e.op.valued() && e.loc == l && canRunAfter(r.a, start, e.at) {
					all = append(all, e)
				}
			}

			writes := slices.ContainsFunc(all, func(e *effect) bool { return e.op == Write })
			if !writes || len(all) == len(inside) && (!repeats || !slices.ContainsFunc(inside, func(e *effect) bool { return e.op == Write })) {
				continue
			}

			found := SharedObject{Function: s.p.idFor(fn), Object: name, Position: s.p.position(positionOf(start))}
			for _, e := range all {
				found.Accesses = append(found.Accesses, s.access(e))
			}

			found.Accesses = sortAccesses(found.Accesses)
			s.out.Goroutines = append(s.out.Goroutines, found)
		}
	}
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
	return start.Block() == at.Block() && a.precedes(start, at) || canFollow(start.Block(), at.Block())
}

// held notes the objects stored in several places, by more than one statement
// of the function: what a single call does shows in the function it calls.
func (s *sharing) held(r *recorder) {
	type place struct {
		object, holder loc
	}

	a := r.a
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

// changed notes the writes of fn through a field that points to an object.
func (s *sharing) changed(fn *ssa.Function, effects []*effect) {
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

			s.changes[name] = append(s.changes[name], Mutation{Function: s.p.idFor(fn), Field: name, Effect: s.p.render(fn, e), Fresh: madeBy(e.loc.origin, fn)})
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
	slices.SortFunc(out.Goroutines, func(a, b SharedObject) int {
		return cmp.Or(cmp.Compare(a.Function, b.Function), comparePositions(a.Position, b.Position), cmp.Compare(a.Object, b.Object))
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
	slices.SortFunc(out.Held, func(a, b HeldObject) int {
		return cmp.Or(cmp.Compare(a.Function, b.Function), cmp.Compare(a.Object, b.Object))
	})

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
