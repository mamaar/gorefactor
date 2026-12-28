package semantics

import (
	"maps"
	"slices"

	"golang.org/x/tools/go/ssa"
)

// summary is what callers need to know of a function, in terms of its
// parameters, captures and globals.
type summary struct {
	results []vals
	// heap holds the stores a caller can observe, to its own objects or to
	// objects the function makes and hands out.
	heap    []heapStore
	effects []*effect // the opEscape, opUnknown and opCopy ones too
	// overwrites holds the places of a caller that only something without a
	// name is stored to, such as nil.
	overwrites []loc
	allocs     []ssa.Instruction

	// ordinals numbers the objects the function makes and hands out, and
	// clobbered holds those among them that unknown code may have changed.
	ordinals  map[*origin]int
	clobbered map[*origin]bool

	// provisional is set while the functions of a recursive group settle.
	// What is certain in it may not be in the end.
	provisional bool
	// incomplete is set when a bound cut off effects, here or in a callee.
	incomplete bool
}

// unknownLocs returns the values handed to unknown code.
func (s *summary) unknownLocs() []loc {
	var out []loc

	for _, e := range s.effects {
		if e.op == opUnknown && e.loc.path != nil && !slices.Contains(out, e.loc) {
			out = append(out, e.loc)
		}
	}

	return out
}

type heapStore struct {
	loc locMay
	val val
}

// maxHeap bounds the stores a summary holds. Those to the objects closest to
// the parameters and results are kept; of the others only that something may
// have been stored.
const maxHeap = 100

// export fills in the objects and stores a caller can observe.
func (r *recorder) export() {
	a, sum := r.a, r.sum

	var queue []*origin

	have := make(map[heapStore]bool)
	for _, h := range sum.heap {
		have[h] = true
	}

	queued := make(map[*origin]bool)

	hand := func(vs vals) {
		for _, v := range vs {
			if queued[v.origin] || !a.owns(v.origin) {
				continue
			}

			queued[v.origin] = true
			queue = append(queue, v.origin)

			_, numbered := sum.ordinals[v.origin]
			if !numbered {
				sum.ordinals[v.origin] = len(sum.ordinals)
			}
		}
	}
	export := func(o *origin) {
		stores := slices.DeleteFunc(observable(a.cells[o]), func(h heapStore) bool { return have[h] })
		if len(sum.heap)+len(stores) > maxHeap {
			sum.incomplete = true

			_, made := sum.ordinals[o]
			if made {
				sum.clobbered[o] = true
			}

			return
		}

		for _, h := range stores {
			sum.heap = append(sum.heap, h)
			hand(vals{h.val})
		}
	}

	for _, vs := range sum.results {
		hand(vs)
	}

	sum.overwrites = nil

	for _, o := range a.origins {
		visible := o.kind == originParam || o.kind == originCapture || o.kind == originAlloc && !a.owns(o)
		if visible {
			export(o)
		}
	}

	stored := make(map[loc]bool)
	for _, h := range sum.heap {
		stored[h.loc.loc] = true
	}

	for _, e := range sum.effects {
		if e.op == Write && e.loc.origin.kind != originGlobal && !stored[e.loc] {
			stored[e.loc] = true
			sum.overwrites = append(sum.overwrites, e.loc)
		}
	}

	for len(queue) > 0 {
		o := queue[0]
		queue = queue[1:]

		if a.clobbered[o] {
			sum.clobbered[o] = true
		}

		export(o)
	}
}

// observable returns the values stored in cells, each once per location. A
// caller cannot tell the stores apart, so of several to a location none is
// certain to be the last.
func observable(cells []*cell) []heapStore {
	type stored struct {
		loc loc
		val ref
	}

	var out []heapStore

	first := make(map[loc]*cell)
	several := make(map[loc]bool)
	seen := make(map[stored]bool)

	for _, c := range cells {
		have := first[c.loc]
		if have == nil {
			first[c.loc] = c
		} else if have.at != c.at || have.src != c.src {
			several[c.loc] = true
		}

		if c.stores && !seen[stored{c.loc, c.val}] {
			seen[stored{c.loc, c.val}] = true
			out = append(out, heapStore{locMay{c.loc, c.may}, val{c.val, c.valMay}})
		}
	}

	for i := range out {
		out[i].loc.may = out[i].loc.may || several[out[i].loc.loc]
	}

	return out
}

// translation puts what the summary of a callee says in terms of its caller.
type translation struct {
	a      *flow
	call   ssa.CallInstruction
	target target
	sum    *summary
}

// uncertain reports whether the call may not have the effects of the callee.
func (tr translation) uncertain() bool {
	return tr.target.resolution != Exact || tr.sum.provisional
}

// renamed returns the object of the caller that stands for the object o the
// callee makes and hands out. Within a recursive group one object stands for
// all, as there is no bound to how many a call can make.
func (tr translation) renamed(o *origin) *origin {
	made := origin{kind: originAlloc, site: tr.call}
	if !tr.a.group[tr.target.fn] {
		made.index, made.typ, made.aggregate = tr.sum.ordinals[o], o.typ, o.aggregate
	}

	return tr.a.p.paths.origin(made)
}

// returned reports whether o is a variable of the caller that comes back from
// the callee, which was handed a closure capturing it.
func (tr translation) returned(o *origin) bool {
	return tr.a.owns(o) && tr.a.fn != tr.target.fn
}

// base returns what the object a path of the callee starts from is for the
// caller. ok is false when it is the same for both.
func (tr translation) base(o *origin) (vs vals, ok bool) {
	a := tr.a

	switch o.kind {
	case originParam:
		if tr.target.kind == KindCallback {
			return vals{{ref{loc: loc{unknownOrigin, rootPath}}, true}}, true
		}

		s := a.p.graph.byInstr[tr.call]

		args := argsOf(s)
		if o.index >= len(args) {
			return nil, true
		}

		return a.of(args[o.index]), true
	case originCapture:
		return tr.binding(o.index), true
	}

	return nil, false
}

// binding returns what the i-th variable the callee captures is for the caller.
func (tr translation) binding(i int) vals {
	mc, ok := tr.call.Common().Value.(*ssa.MakeClosure)
	if ok && mc.Fn == tr.target.fn {
		return tr.a.of(mc.Bindings[i])
	}

	var out vals

	for _, mc := range tr.a.p.graph.closures[tr.target.fn] {
		out.addAll(tr.a.captured(mc, i, 0), true)
	}

	return out
}

// captured returns the i-th variable mc captures, which may be made in another
// function than a's.
func (a *flow) captured(mc *ssa.MakeClosure, i, depth int) vals {
	b := mc.Bindings[i]
	if mc.Parent() == a.fn {
		return a.of(b)
	}

	switch b := b.(type) {
	case *ssa.Alloc:
		return a.made(b, pointee(b.Type()), true)
	case *ssa.FreeVar:
		if depth == maxHeapSteps {
			break
		}

		var out vals

		for _, outer := range a.p.graph.closures[mc.Parent()] {
			out.addAll(a.captured(outer, slices.Index(mc.Parent().FreeVars, b), depth+1), true)
		}

		return out
	}

	return vals{{ref{loc: loc{unknownOrigin, rootPath}}, true}}
}

// locs returns the places of the caller that l of the callee is.
func (tr translation) locs(l loc) []locMay {
	_, handedOut := tr.sum.ordinals[l.origin]
	if handedOut {
		return []locMay{{loc{tr.renamed(l.origin), l.path}, false}}
	}

	closed := tr.a.p.paths.closed(l.path)

	base, ok := tr.base(l.origin)

	switch {
	case !ok && tr.returned(l.origin):
		return tr.reenter(l, closed.elems())
	case !ok:
		return []locMay{{l, false}}
	}

	if closed.parent != nil {
		return tr.a.follow(base, closed.elems(), l.path.open, tr.call, 0)
	}

	// The object itself, as when a captured variable is assigned.
	out := make([]locMay, 0, len(base))

	for _, v := range base {
		if l.path.open {
			v.path = tr.a.p.paths.opened(v.path)
		}

		out = append(out, locMay{v.loc, v.may})
	}

	return out
}

// reenter returns the places the steps of l lead to from its object, going
// through what the caller stored there.
func (tr translation) reenter(l loc, elems []elem) []locMay {
	locs := []locMay{{loc{l.origin, rootPath}, false}}
	for _, e := range elems {
		locs = tr.a.enter(locs, e, tr.call, 0)
	}

	if l.path.open {
		for i := range locs {
			locs[i] = locMay{loc{locs[i].origin, tr.a.p.paths.opened(locs[i].path)}, true}
		}
	}

	return locs
}

// value returns what v of the callee can be for the caller.
func (tr translation) value(v val) vals {
	closed := tr.a.p.paths.closed(v.path)
	_, handedOut := tr.sum.ordinals[v.origin]
	base, changed := tr.base(v.origin)

	switch {
	case handedOut:
		v.loc = loc{tr.renamed(v.origin), v.path}
		return vals{v}
	case !changed && (closed.parent == nil || !tr.returned(v.origin)):
		return vals{v}
	case closed.parent == nil && !v.path.open:
		return base
	}

	var out vals

	for _, l := range tr.locs(v.loc) {
		if v.addr || l.path.open {
			out.add(val{ref{l.loc, v.addr}, l.may})
			continue
		}

		out.addAll(tr.a.contents(l, tr.call, 0), false)
	}

	return out
}

// callGroup is a set of functions that call each other, or a single function.
type callGroup struct {
	fns       []*ssa.Function
	recursive bool
}

// callGroups returns the strongly connected components of the call graph, each
// after those it calls.
func (p *Program) callGroups() []callGroup {
	if p.groups != nil {
		return p.groups
	}

	g := p.sites()
	t := tarjan{p: p, g: g, index: make(map[*ssa.Function]int), low: make(map[*ssa.Function]int), on: make(map[*ssa.Function]bool)}

	for _, fn := range p.funcs {
		_, seen := t.index[fn]
		if !seen {
			t.visit(fn)
		}
	}

	p.groups = t.groups

	return p.groups
}

type tarjan struct {
	p      *Program
	g      *siteGraph
	index  map[*ssa.Function]int
	low    map[*ssa.Function]int
	on     map[*ssa.Function]bool
	stack  []*ssa.Function
	groups []callGroup
}

func (t *tarjan) visit(fn *ssa.Function) {
	t.index[fn] = len(t.index)
	t.low[fn] = t.index[fn]
	t.on[fn] = true
	t.stack = append(t.stack, fn)
	self := false

	for _, s := range t.g.out[fn] {
		for _, callee := range s.targets {
			_, seen := t.index[callee.fn]

			switch {
			case !seen:
				t.visit(callee.fn)
				t.low[fn] = min(t.low[fn], t.low[callee.fn])
			case t.on[callee.fn]:
				t.low[fn] = min(t.low[fn], t.index[callee.fn])
				self = self || callee.fn == fn
			}
		}
	}

	if t.low[fn] != t.index[fn] {
		return
	}

	at := slices.Index(t.stack, fn)
	group := callGroup{fns: slices.Clone(t.stack[at:])}
	group.recursive = len(group.fns) > 1 || self
	t.stack = t.stack[:at]

	for _, member := range group.fns {
		t.on[member] = false
	}

	t.groups = append(t.groups, group)
}

// maxRounds bounds how often the functions of a recursive group are analysed
// until their summaries settle, and refinements how often after that, to tell
// what is certain.
const (
	maxRounds   = 30
	refinements = 2
)

// summarize computes the summaries of fns and all they call, callees first.
// p.mu must be held.
func (p *Program) summarize(fns []*ssa.Function) {
	needed := make(map[*ssa.Function]bool)
	queue := slices.Clone(fns)

	for len(queue) > 0 {
		fn := queue[len(queue)-1]
		queue = queue[:len(queue)-1]

		if needed[fn] || p.summaries[fn] != nil {
			continue
		}

		needed[fn] = true

		for _, s := range p.sites().out[fn] {
			for _, t := range s.targets {
				queue = append(queue, t.fn)
			}
		}
	}

	if len(needed) == 0 {
		return
	}

	for _, group := range p.callGroups() {
		if needed[group.fns[0]] {
			p.checkCanceled()
			p.settle(group)
		}
	}
}

func (p *Program) summaryOf(fn *ssa.Function) *summary { return p.summaries[fn] }

func (p *Program) settle(group callGroup) {
	fns := slices.DeleteFunc(slices.Clone(group.fns), func(fn *ssa.Function) bool { return len(fn.Blocks) == 0 })

	if !group.recursive {
		for _, fn := range fns {
			p.summaries[fn] = p.analyze(fn, nil, p.summaryOf).record(nil)
		}

		return
	}

	members := make(map[*ssa.Function]bool)
	stale := make(map[*ssa.Function]bool)

	for _, fn := range fns {
		members[fn], stale[fn] = true, true
		p.summaries[fn] = &summary{results: make([]vals, fn.Signature.Results().Len()), provisional: true}
	}

	callers := p.callersWithin(members)

	for round := 0; round < maxRounds && len(stale) > 0; round++ {
		for _, fn := range fns {
			if !stale[fn] {
				continue
			}

			delete(stale, fn)

			known := p.summaries[fn]
			sum := p.analyze(fn, members, p.summaryOf).record(known)
			sum.provisional = true
			p.summaries[fn] = sum

			if sum.size() != known.size() {
				for _, caller := range callers[fn] {
					stale[caller] = true
				}
			}
		}
	}

	for range refinements {
		refined := make(map[*ssa.Function]*summary, len(fns))

		for _, fn := range fns {
			refined[fn] = p.analyze(fn, members, p.summaryOf).record(nil)
			refined[fn].incomplete = refined[fn].incomplete || len(stale) > 0
		}

		maps.Copy(p.summaries, refined)
	}
}

// callersWithin returns, for each of fns, those among fns that call it.
func (p *Program) callersWithin(fns map[*ssa.Function]bool) map[*ssa.Function][]*ssa.Function {
	callers := make(map[*ssa.Function][]*ssa.Function)

	for fn := range fns {
		for _, s := range p.graph.out[fn] {
			for _, t := range s.targets {
				if fns[t.fn] && !slices.Contains(callers[t.fn], fn) {
					callers[t.fn] = append(callers[t.fn], fn)
				}
			}
		}
	}

	return callers
}

// size grows with each round until a summary holds all it ever will: sets only
// gain members.
func (s *summary) size() [4]int {
	n := 0
	for _, r := range s.results {
		n += len(r)
	}

	return [4]int{n, len(s.heap), len(s.effects), len(s.ordinals) + len(s.clobbered)}
}

// isAbove reports whether owner, a function that makes closures, calls fn,
// directly or not.
func (p *Program) isAbove(owner, fn *ssa.Function) bool {
	if p.above == nil {
		p.findAbove()
	}

	n, ok := p.owners[owner]

	return ok && p.above[fn][n/64]&(1<<(n%64)) != 0
}

func (p *Program) findAbove() {
	p.owners = make(map[*ssa.Function]int)

	for _, fn := range p.funcs {
		for _, mc := range p.graph.closures[fn] {
			_, known := p.owners[mc.Parent()]
			if !known {
				p.owners[mc.Parent()] = len(p.owners)
			}
		}
	}

	groups := p.callGroups()
	p.above = make(map[*ssa.Function][]uint64, len(p.funcs))

	for _, fn := range p.funcs {
		p.above[fn] = make([]uint64, len(p.owners)/64+1)
	}

	pass := func(caller, callee *ssa.Function) {
		for i, word := range p.above[caller] {
			p.above[callee][i] |= word
		}

		n, ok := p.owners[caller]
		if ok {
			p.above[callee][n/64] |= 1 << (n % 64)
		}
	}

	// Callers first. What is above one of a recursive group is above all of it.
	for _, g := range slices.Backward(groups) {
		if g.recursive {
			for _, fn := range g.fns {
				pass(fn, g.fns[0])
			}

			for _, fn := range g.fns {
				copy(p.above[fn], p.above[g.fns[0]])
			}
		}

		for _, fn := range g.fns {
			for _, s := range p.graph.out[fn] {
				for _, t := range s.targets {
					pass(fn, t.fn)
				}
			}
		}
	}
}
