package semantics

import (
	"go/token"
	gotypes "go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

// flow is what the values and memory of one function can hold. It does not
// follow the order of statements, except that a variable stored once holds that
// value wherever the store must have happened. Parameters and globals are taken
// not to alias each other.
type flow struct {
	p  *Program
	fn *ssa.Function
	// summaryOf returns the summary of a callee, or nil for one without a body.
	summaryOf func(*ssa.Function) *summary
	// group holds the functions that call fn back.
	group map[*ssa.Function]bool

	values map[ssa.Value]vals
	tuples map[ssa.Value][]vals

	cells   map[*origin][]*cell
	cellSet map[cellKey]*cell
	cellsAt map[loc][]*cell
	parted  map[loc]bool // locations with a store to a part of them
	// overwritten holds the places a callee sets to something without a name,
	// such as nil.
	overwritten map[loc]bool
	origins     []*origin // the keys of cells, in the order found
	// clobbered holds the objects handed to unknown code, which may have
	// changed them.
	clobbered map[*origin]bool

	// incomplete is set when a bound cut off stores.
	incomplete bool

	order   map[ssa.Instruction]int // place in its block, filled on first use
	changed bool
	settled bool // set for the last pass, when a value still without a name has none

	// held caches contents for the instruction heldAt until memory changes: a
	// call asks for the same places once per effect of its callee.
	held   map[heldKey]vals
	heldAt ssa.Instruction
}

type heldKey struct {
	locMay
	depth int
}

// cell is a store to a location.
type cell struct {
	cellKey
	stores bool // whether val is set; it is not for a constant
	may    bool // whether loc is only one of several it may write to
	valMay bool
	// aggregate is set when a struct or array is stored, by copy.
	aggregate bool
	// flat is set when nothing can be changed through the stored value.
	flat bool
}

type cellKey struct {
	loc loc
	val ref
	at  ssa.Instruction
	src ssa.Value // the stored value, nil for a store made by a callee
}

// maxPasses bounds the passes over one function. Values settle in a few, as
// paths and value sets are bounded.
const maxPasses = 20

func (p *Program) analyze(fn *ssa.Function, group map[*ssa.Function]bool, summaryOf func(*ssa.Function) *summary) *flow {
	a := &flow{
		p: p, fn: fn, group: group, summaryOf: summaryOf,
		values:      make(map[ssa.Value]vals),
		tuples:      make(map[ssa.Value][]vals),
		cells:       make(map[*origin][]*cell),
		cellSet:     make(map[cellKey]*cell),
		cellsAt:     make(map[loc][]*cell),
		parted:      make(map[loc]bool),
		clobbered:   make(map[*origin]bool),
		overwritten: make(map[loc]bool),
	}

	for i, param := range fn.Params {
		a.values[param] = vals{{loc: loc{p.paths.origin(paramOrigin(fn, i)), rootPath}}}
	}

	for i, v := range fn.FreeVars {
		a.values[v] = vals{{loc: loc{p.paths.origin(captureOrigin(fn, i)), rootPath}}}
	}

	for range maxPasses {
		a.changed = false

		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				a.transfer(instr)
			}
		}

		if !a.changed && a.settled {
			break
		}

		a.settled = a.settled || !a.changed
	}

	return a
}

// of returns what v can be.
func (a *flow) of(v ssa.Value) vals {
	g, ok := v.(*ssa.Global)
	if ok {
		return vals{{loc: a.globalLoc(g), addr: true}}
	}

	return a.values[v]
}

func (a *flow) globalLoc(g *ssa.Global) loc {
	return loc{a.p.paths.origin(origin{kind: originGlobal, global: g, typ: pointee(g.Type()), aggregate: isAggregate(pointee(g.Type()))}), rootPath}
}

func pointee(t gotypes.Type) gotypes.Type {
	ptr, ok := t.Underlying().(*gotypes.Pointer)
	if ok {
		return ptr.Elem()
	}

	return t
}

func (a *flow) set(v ssa.Value, vs vals, may bool) {
	vs = fitting(vs, v.Type())
	if len(vs) == 0 {
		return
	}

	have := a.values[v]
	if have.addAll(vs, may) {
		a.values[v] = have
		a.changed = true
	}
}

func (a *flow) setTuple(v ssa.Value, i int, vs vals, may bool) {
	t := a.tuples[v]
	if t == nil {
		tuple, ok := v.Type().(*gotypes.Tuple)
		if !ok {
			return
		}

		t = make([]vals, tuple.Len())
		a.tuples[v] = t
	}

	if t[i].addAll(fitting(vs, v.Type().(*gotypes.Tuple).At(i).Type()), may) {
		a.changed = true
	}
}

// made returns the object instr makes.
func (a *flow) made(instr ssa.Instruction, t gotypes.Type, addr bool) vals {
	return vals{{loc: loc{a.p.paths.origin(origin{kind: originAlloc, site: instr, typ: t, aggregate: isAggregate(t)}), rootPath}, addr: addr}}
}

func fieldElem(t gotypes.Type, i int) elem {
	st := pointee(t).Underlying().(*gotypes.Struct)
	f := st.Field(i)
	e := elem{kind: elemField, field: f.Origin(), aggregate: isAggregate(f.Type())}

	named := namedOf(t)
	if named != nil {
		e.owner = named.Obj()
	}

	return e
}

// indexElem is the step from a container of type t to its elements.
func indexElem(t gotypes.Type) elem {
	of := elementOf(t)
	return elem{kind: elemIndex, aggregate: of != nil && isAggregate(of)}
}

// elementOf returns the type of the elements of a container of type t, or of
// the array t points to, or nil.
func elementOf(t gotypes.Type) gotypes.Type {
	switch u := pointee(t).Underlying().(type) {
	case *gotypes.Slice:
		return u.Elem()
	case *gotypes.Array:
		return u.Elem()
	case *gotypes.Map:
		return u.Elem()
	case *gotypes.Chan:
		return u.Elem()
	}

	return nil
}

// keyElem is the step from a map of type t to its keys.
func keyElem(t gotypes.Type) elem {
	m, ok := t.Underlying().(*gotypes.Map) // not in the body of a generic function
	return elem{kind: elemKey, aggregate: ok && isAggregate(m.Key())}
}

func derefElem(t gotypes.Type) elem { return elem{kind: elemDeref, aggregate: isAggregate(pointee(t))} }

type locMay struct {
	loc
	may bool
}

// step returns the location e leads to from v.
func (a *flow) step(v val, e elem) locMay {
	if e.kind == elemDeref && v.addr {
		return locMay{v.loc, v.may}
	}

	return locMay{loc{v.origin, a.p.paths.add(v.path, v.own(e))}, v.may || v.path.open}
}

// own returns e as a step of the type l has: a struct converted to another type
// is still made of its own fields.
func (l loc) own(e elem) elem {
	if e.kind != elemField {
		return e
	}

	t := l.typ()
	if t == nil {
		return e
	}

	st, ok := pointee(t).Underlying().(*gotypes.Struct)
	if !ok {
		return e
	}

	for i := range st.NumFields() {
		f := st.Field(i)
		if f.Origin() == e.field {
			return e
		}

		if f.Name() == e.field.Name() {
			return fieldElem(t, i)
		}
	}

	return e
}

func (a *flow) steps(vs vals, e elem) []locMay {
	out := make([]locMay, 0, len(vs))
	for _, v := range vs {
		if v.fits(e) {
			out = append(out, a.step(v, e))
		}
	}

	return out
}

// fits reports whether the type of l can have the step e. A place that stands
// for many holds values of all their types.
func (l loc) fits(e elem) bool {
	t := l.typ()
	if t == nil || e.kind == elemDeref {
		return true
	}

	switch u := pointee(t).Underlying().(type) {
	case *gotypes.Interface, *gotypes.Pointer, *gotypes.Signature:
		return true
	case *gotypes.Map:
		return e.kind == elemIndex || e.kind == elemKey
	case *gotypes.Slice, *gotypes.Array, *gotypes.Chan:
		return e.kind == elemIndex
	case *gotypes.Struct:
		if e.kind != elemField {
			return false
		}

		for f := range u.Fields() {
			if f.Name() == e.field.Name() {
				return true
			}
		}
	}

	return false
}

// typ returns the type of what l holds, or nil when it is not known.
func (l loc) typ() gotypes.Type {
	switch {
	case l.path.open:
		return nil
	case l.path.parent == nil:
		return l.origin.typ
	case l.path.elem.kind == elemField:
		return l.path.elem.field.Type()
	}

	outer := loc{l.origin, l.path.parent}.typ()
	if outer == nil {
		return nil
	}

	if l.path.elem.kind == elemDeref {
		ptr, ok := outer.Underlying().(*gotypes.Pointer)
		if !ok {
			return nil
		}

		return ptr.Elem()
	}

	if l.path.elem.kind == elemKey {
		m, ok := pointee(outer).Underlying().(*gotypes.Map)
		if !ok {
			return nil
		}

		return m.Key()
	}

	return elementOf(outer)
}

// canBe reports whether a value, or the address of a value, of type have can be
// in a place of type want. It errs on the side of yes.
func canBe(have, want gotypes.Type) bool {
	if have == nil || want == nil || have == want {
		return true
	}

	x, y := gotypes.Unalias(pointee(have)), gotypes.Unalias(pointee(want))
	ux, uy := x.Underlying(), y.Underlying()

	if isOpaque(x) || isOpaque(y) || isOpaque(ux) || isOpaque(uy) {
		return true
	}

	_, basicX := ux.(*gotypes.Basic)
	_, basicY := uy.(*gotypes.Basic)
	sx, structX := ux.(*gotypes.Struct)
	sy, structY := uy.(*gotypes.Struct)

	switch {
	case basicX != basicY || structX != structY:
		return false
	case !structX:
		return true
	}

	nx, ny := namedOf(x), namedOf(y)

	return nx == nil || ny == nil || nx.Origin() == ny.Origin() || gotypes.IdenticalIgnoreTags(sx, sy) || isType(nx.Obj(), ny.Obj())
}

// isOpaque reports whether values of t can be of other types.
func isOpaque(t gotypes.Type) bool {
	switch t := t.(type) {
	case *gotypes.Interface, *gotypes.TypeParam, *gotypes.Pointer, *gotypes.Tuple:
		return true
	case *gotypes.Basic:
		return t.Kind() == gotypes.UnsafePointer
	}

	return false
}

// fitting returns those of vs that can be in a place of type t.
func fitting(vs vals, t gotypes.Type) vals {
	unfit := func(v val) bool { return !canBe(v.typ(), t) }
	if !slices.ContainsFunc(vs, unfit) {
		return vs
	}

	return slices.DeleteFunc(slices.Clone(vs), unfit)
}

// follow returns the locations elems lead to from vs, going through what the
// function stores on the way.
func (a *flow) follow(vs vals, elems []elem, open bool, at ssa.Instruction, depth int) []locMay {
	if len(elems) == 0 {
		return nil
	}

	locs := a.steps(vs, elems[0])
	for _, e := range elems[1:] {
		locs = a.enter(locs, e, at, depth)
	}

	if open {
		for i, l := range locs {
			locs[i] = locMay{loc{l.origin, a.p.paths.opened(l.path)}, true}
		}
	}

	return locs
}

// enter returns the locations e leads to from what locs hold.
func (a *flow) enter(locs []locMay, e elem, at ssa.Instruction, depth int) []locMay {
	var out []locMay

	add := func(l locMay) {
		i := slices.IndexFunc(out, func(have locMay) bool { return have.loc == l.loc })

		switch {
		case i >= 0:
			out[i].may = out[i].may || l.may
		case len(out) < maxVals:
			out = append(out, l)
		case len(out) == maxVals:
			out = append(out, locMay{tooMany, true})
		}
	}

	for _, l := range locs {
		if len(out) > maxVals {
			break
		}

		if l.aggregate() {
			add(locMay{loc{l.origin, a.p.paths.add(l.path, l.own(e))}, l.may})
			continue
		}

		for _, v := range a.contents(l, at, depth) {
			if v.fits(e) {
				add(a.step(v, e))
			}
		}
	}

	if len(out) > 1 {
		for i := range out {
			out[i].may = true
		}
	}

	return out
}

// maxHeapSteps bounds how many stored values are followed to find what one
// location holds; a cycle in memory would have no end.
const maxHeapSteps = 4

// contents returns what l can hold when at runs.
func (a *flow) contents(l locMay, at ssa.Instruction, depth int) vals {
	if a.heldAt != at || a.held == nil {
		a.held, a.heldAt = make(map[heldKey]vals), at
	}

	key := heldKey{l, depth}

	vs, ok := a.held[key]
	if ok {
		return vs
	}

	if l.may {
		vs = markMay(slices.Clone(a.contents(locMay{l.loc, false}, at, depth)))
	} else {
		vs = a.findContents(l.loc, at, depth)
	}

	a.held[key] = vs

	return vs
}

func (a *flow) findContents(l loc, at ssa.Instruction, depth int) vals {
	held := val{loc: l}
	if depth >= maxHeapSteps {
		held.may = true
		return vals{held}
	}

	var (
		out     vals
		first   *cell
		several bool // whether more than one store covers l
	)

	partial := a.parted[loc{l.origin, whole(l.path)}] // whether some store sets only a part of l

	for _, c := range a.covers(l) {
		if first == nil {
			first = c.cell
		}

		several = several || first.at != c.at || first.src != c.src || first.loc != c.loc

		if !c.stores || len(out) > maxVals {
			continue
		}

		v := val{ref: c.val, may: c.valMay || c.may}

		if len(c.rest) == 0 {
			out.add(v)
			continue
		}

		for _, part := range a.follow(vals{v}, c.rest, false, at, depth+1) {
			out.addAll(a.contents(part, at, depth+1), false)
		}
	}

	fresh := l.origin.kind == originAlloc
	altered := l.path.open || a.clobbered[l.origin]

	if fresh && altered {
		held = val{loc: tooMany, may: true}
	}

	switch {
	case first == nil:
		return vals{held}
	case !fresh || altered || partial:
		out.addAll(vals{held}, true)
		return markMay(out)
	case several || first.may || l.path.hasIndex() || a.isOverwritten(l) || !a.precedes(first.at, at):
		return markMay(out)
	}

	return out
}

// overwrite notes that a callee sets l to something without a name.
func (a *flow) overwrite(l loc) {
	l.path = whole(l.path)
	if a.overwritten[l] {
		return
	}

	a.overwritten[l] = true
	a.part(l)
	a.changed, a.held = true, nil
}

// part notes that something l is part of is not stored as a whole.
func (a *flow) part(l loc) {
	for at := whole(l.path); at.parent != nil; {
		at = at.parent
		a.parted[loc{l.origin, at}] = true
	}
}

// isOverwritten reports whether a callee sets l, or something it is part of, to
// something without a name.
func (a *flow) isOverwritten(l loc) bool {
	if len(a.overwritten) == 0 {
		return false
	}

	for at := whole(l.path); ; at = at.parent {
		if a.overwritten[loc{l.origin, at}] || a.overwritten[loc{l.origin, a.p.paths.opened(at)}] {
			return true
		}

		if at.parent == nil {
			return false
		}
	}
}

func markMay(vs vals) vals {
	for i := range vs {
		vs[i].may = true
	}

	return vs
}

// covering is a store that sets all of a location, with the steps from what was
// stored to the location.
type covering struct {
	*cell
	rest []elem
}

// covers returns the stores that set all of l. They are to l itself or to
// something it is part of, so its path leads to them.
func (a *flow) covers(l loc) []covering {
	var out []covering

	add := func(at *path, rest []elem) {
		for _, c := range a.cellsAt[loc{l.origin, at}] {
			out = append(out, covering{c, rest})
		}
	}

	if l.path.open {
		for _, c := range a.cells[l.origin] {
			_, under := a.p.paths.closed(c.loc.path).under(whole(a.p.paths.closed(l.path)))
			if under {
				out = append(out, covering{c, nil})
			}
		}
	} else {
		add(l.path, nil)
		add(a.p.paths.opened(l.path), nil)
	}

	elems := l.path.elems()

	for at := l.path; at.parent != nil; {
		at = at.parent
		rest := elems[at.depth:]

		add(at, rest)
		add(a.p.paths.opened(at), nil)

		if rest[0].kind != elemDeref {
			add(a.p.paths.add(at, elem{kind: elemDeref, aggregate: true}), rest)
		}
	}

	return out
}

// precedes reports whether x has run whenever y runs.
func (a *flow) precedes(x, y ssa.Instruction) bool {
	if x.Block() != y.Block() {
		return x.Block().Dominates(y.Block())
	}

	if a.order == nil {
		a.order = make(map[ssa.Instruction]int)

		for _, b := range a.fn.Blocks {
			for i, instr := range b.Instrs {
				a.order[instr] = i
			}
		}
	}

	return a.order[x] < a.order[y]
}

// store records that src, which can be vs, is stored to locs.
func (a *flow) store(locs []locMay, vs vals, at ssa.Instruction, src ssa.Value) {
	for _, l := range locs {
		c := cell{loc: l.loc, at: at, src: src, may: l.may || len(locs) > 1}
		if src != nil {
			c.aggregate = isAggregate(src.Type())
			c.flat = holdsNoPointer(src)
		}

		if len(vs) == 0 {
			a.addCell(c)
			continue
		}

		for _, v := range fitting(vs, l.typ()) {
			c.val, c.stores, c.valMay = v.ref, true, v.may
			a.addCell(c)
		}
	}
}

// maxCells bounds the stores told apart for one object. Past it the object
// counts as changed by unknown code.
const maxCells = 100

func (a *flow) addCell(c cell) {
	if c.loc.origin.kind == originUnknown {
		return // reading it back gives an unknown object either way
	}

	have := a.cellSet[c.cellKey]
	if have == nil && len(a.cells[c.loc.origin]) >= maxCells {
		if !a.clobbered[c.loc.origin] {
			a.changed, a.held = true, nil
		}

		a.clobbered[c.loc.origin] = true
		a.incomplete = true

		return
	}

	if have == nil {
		have = &c
		a.cellSet[c.cellKey] = have

		if a.cells[c.loc.origin] == nil {
			a.origins = append(a.origins, c.loc.origin)
		}

		a.cells[c.loc.origin] = append(a.cells[c.loc.origin], have)
		a.cellsAt[c.loc] = append(a.cellsAt[c.loc], have)

		a.part(c.loc)
		a.changed, a.held = true, nil

		return
	}

	if c.may && !have.may || c.valMay && !have.valMay {
		have.may = have.may || c.may
		have.valMay = have.valMay || c.valMay
		a.changed, a.held = true, nil
	}
}

// load returns what the locations e leads to from vs hold.
func (a *flow) load(vs vals, e elem, at ssa.Instruction) vals {
	var out vals

	for _, l := range a.steps(vs, e) {
		out.addAll(a.contents(l, at, 0), false)
	}

	return out.asAlternatives()
}

// transfer updates what the result of instr can be, and what it stores.
func (a *flow) transfer(instr ssa.Instruction) {
	switch instr := instr.(type) {
	case *ssa.Store:
		a.store(a.steps(a.of(instr.Addr), derefElem(instr.Addr.Type())), a.of(instr.Val), instr, instr.Val)
	case *ssa.MapUpdate:
		a.store(a.steps(a.of(instr.Map), indexElem(instr.Map.Type())), a.of(instr.Value), instr, instr.Value)

		if !pointsNowhere(instr.Key.Type()) {
			a.store(a.steps(a.of(instr.Map), keyElem(instr.Map.Type())), a.of(instr.Key), instr, instr.Key)
		}
	case *ssa.Send:
		a.store(a.steps(a.of(instr.Chan), indexElem(instr.Chan.Type())), a.of(instr.X), instr, instr.X)
	case *ssa.Select:
		a.transferSelect(instr)
	case ssa.CallInstruction:
		a.transferCall(instr)
	case ssa.Value:
		a.transferValue(instr)
	}
}

func (a *flow) transferSelect(sel *ssa.Select) {
	received := 2 // after the index of the case and whether something was received

	for _, state := range sel.States {
		e := indexElem(state.Chan.Type())
		if state.Dir == gotypes.SendOnly {
			a.store(a.steps(a.of(state.Chan), e), a.of(state.Send), sel, state.Send)
			continue
		}

		a.setTuple(sel, received, a.load(a.of(state.Chan), e, sel), true)
		received++
	}
}

func (a *flow) transferValue(v ssa.Value) {
	instr := v.(ssa.Instruction)

	switch v := v.(type) {
	case *ssa.Alloc:
		a.set(v, a.made(instr, pointee(v.Type()), true), false)
	case *ssa.MakeMap, *ssa.MakeChan, *ssa.MakeSlice:
		a.set(v, a.made(instr, v.Type(), false), false)
	case *ssa.MakeClosure:
		// A closure holds what it captures, as the elements of an object.
		closure := a.made(instr, v.Type(), false)
		a.set(v, closure, false)

		for _, b := range v.Bindings {
			a.store(a.steps(closure, elem{kind: elemIndex}), a.of(b), instr, b)
		}
	case *ssa.FieldAddr:
		a.setAddresses(v, a.steps(a.of(v.X), fieldElem(v.X.Type(), v.Field)))
	case *ssa.IndexAddr:
		a.setAddresses(v, a.steps(a.of(v.X), indexElem(v.X.Type())))
	case *ssa.Field:
		a.set(v, a.load(a.of(v.X), fieldElem(v.X.Type(), v.Field), instr), false)
	case *ssa.Index:
		a.set(v, a.load(a.of(v.X), indexElem(v.X.Type()), instr), false)
	case *ssa.Lookup:
		a.setMaybeTuple(v, v.CommaOk, a.load(a.of(v.X), indexElem(v.X.Type()), instr))
	case *ssa.UnOp:
		switch v.Op {
		case token.MUL:
			a.set(v, a.load(a.of(v.X), derefElem(v.X.Type()), instr), false)
		case token.ARROW:
			a.setMaybeTuple(v, v.CommaOk, a.load(a.of(v.X), indexElem(v.X.Type()), instr))
		}
	case *ssa.Next:
		a.transferNext(v)
	case *ssa.Extract:
		t := a.tuples[v.Tuple]
		if t != nil {
			a.set(v, t[v.Index], false)
		}
	case *ssa.TypeAssert:
		a.setMaybeTuple(v, v.CommaOk, a.of(v.X))
	case *ssa.Convert:
		a.transferConvert(v)
	case *ssa.Phi:
		var all vals
		for _, e := range v.Edges {
			all.addAll(a.of(e), false)
		}

		unnamed := a.settled && slices.ContainsFunc(v.Edges, func(e ssa.Value) bool { return len(a.of(e)) == 0 })

		a.set(v, all.asAlternatives(), unnamed)
	case *ssa.ChangeInterface:
		a.set(v, a.of(v.X), false)
	case *ssa.ChangeType:
		a.set(v, a.of(v.X), false)
	case *ssa.MakeInterface:
		a.set(v, a.of(v.X), false)
	case *ssa.SliceToArrayPointer:
		a.set(v, a.of(v.X), false)
	case *ssa.MultiConvert:
		a.set(v, a.of(v.X), true)
	case *ssa.Slice:
		a.set(v, a.of(v.X), false)
	case *ssa.Range:
		a.set(v, a.of(v.X), false)
	}
}

func (a *flow) setAddresses(v ssa.Value, locs []locMay) {
	var vs vals
	for _, l := range locs {
		vs.add(val{ref{l.loc, true}, l.may})
	}

	a.set(v, vs, false)
}

func (a *flow) setMaybeTuple(v ssa.Value, tuple bool, vs vals) {
	if tuple {
		a.setTuple(v, 0, vs, false)
		return
	}

	a.set(v, vs, false)
}

func (a *flow) transferNext(next *ssa.Next) {
	if next.IsString {
		return
	}

	of := a.of(next.Iter)
	m := next.Iter.(*ssa.Range).X.Type()

	a.setTuple(next, 1, a.load(of, keyElem(m), next), true)
	a.setTuple(next, 2, a.load(of, indexElem(m), next), false)
}

func (a *flow) transferConvert(v *ssa.Convert) {
	_, slice := v.Type().Underlying().(*gotypes.Slice)
	from, basic := v.X.Type().Underlying().(*gotypes.Basic)

	switch {
	case slice && basic && from.Info()&gotypes.IsString != 0:
		a.set(v, a.made(v, v.Type(), false), false)
	case pointsNowhere(v.Type()) && !pointsNowhere(v.X.Type()):
		// a string copied from a slice
	default:
		a.set(v, a.of(v.X), isUnsafe(v.Type()) || isUnsafe(v.X.Type()))
	}
}

func isUnsafe(t gotypes.Type) bool {
	b, ok := t.Underlying().(*gotypes.Basic)
	return ok && b.Kind() == gotypes.UnsafePointer
}

// maxTargets bounds the possible callees of one call whose stores and results
// are told apart. Those of a call with more count as unknown; its effects do not.
const maxTargets = 16

func (a *flow) transferCall(call ssa.CallInstruction) {
	builtin, ok := call.Common().Value.(*ssa.Builtin)
	if ok {
		a.transferBuiltin(call, builtin.Name())
		return
	}

	s := a.p.graph.byInstr[call]
	if s == nil {
		return
	}

	if len(s.targets) > maxTargets {
		a.setExternal(call, true)
		a.clobberArgs(s)

		return
	}

	for _, t := range s.targets {
		sum := a.summaryOf(t.fn)
		if sum == nil {
			a.setExternal(call, t.resolution != Exact)
			continue
		}

		tr := translation{a: a, call: call, target: t, sum: sum}
		may := tr.uncertain()

		if t.kind != KindCallback {
			for i, r := range sum.results {
				var vs vals
				for _, v := range r {
					vs.addAll(tr.value(v), v.may)
				}

				a.setResult(call, i, vs.asAlternatives(), may)
			}
		}

		// Translated before any is stored, as each store changes what memory holds.
		type assignment struct {
			locs []locMay
			vs   vals
		}

		stores := make([]assignment, 0, len(sum.heap))

		for _, h := range sum.heap {
			var vs vals
			vs.addAll(tr.value(h.val), h.val.may)

			locs := slices.Clone(tr.locs(h.loc.loc))
			for i := range locs {
				locs[i].may = locs[i].may || h.loc.may || may
			}

			if len(vs) > 0 {
				stores = append(stores, assignment{locs, vs})
			}
		}

		for _, st := range stores {
			a.store(st.locs, st.vs, call, nil)
		}

		for _, l := range sum.overwrites {
			for _, at := range tr.locs(l) {
				if a.owns(at.origin) {
					a.overwrite(at.loc)
				}
			}
		}

		var given vals // to unknown code

		for _, l := range sum.unknownLocs() {
			given = append(given, tr.value(val{loc: l})...)
		}

		for o := range sum.clobbered {
			given = append(given, val{loc: loc{tr.renamed(o), rootPath}, addr: true})
		}

		a.clobber(given)
	}

	if s.resolution == Unresolved || s.open {
		a.setExternal(call, true)
	}

	if runsUnknownCode(a.summaryOf, s) {
		a.clobberArgs(s)
	}
}

// runsUnknownCode reports whether s may run code whose effects are not known.
func runsUnknownCode(summaryOf func(*ssa.Function) *summary, s *site) bool {
	return s.open || s.resolution == Unresolved || slices.ContainsFunc(s.targets, func(t target) bool { return summaryOf(t.fn) == nil })
}

// argsOf returns what s hands to its callee, starting with the receiver of an
// interface call, and the function value of a call through one last.
func argsOf(s *site) []ssa.Value {
	common := s.instr.Common()

	switch {
	case common.IsInvoke():
		return slices.Concat([]ssa.Value{common.Value}, common.Args)
	case s.kind == KindFuncValue:
		return slices.Concat(common.Args, []ssa.Value{common.Value})
	}

	return common.Args
}

func (a *flow) setExternal(call ssa.CallInstruction, may bool) {
	for i := range call.Common().Signature().Results().Len() {
		t := call.Common().Signature().Results().At(i).Type()
		a.setResult(call, i, vals{{loc: loc{a.p.paths.origin(origin{kind: originExternal, site: call, index: i, typ: t, aggregate: isAggregate(t)}), rootPath}}}, may)
	}
}

func (a *flow) setResult(call ssa.CallInstruction, i int, vs vals, may bool) {
	v := call.Value()

	switch {
	case v == nil:
	case call.Common().Signature().Results().Len() == 1:
		a.set(v, vs, may)
	default:
		a.setTuple(v, i, vs, may)
	}
}

// outOfReach reports whether no caller can tell what a path from o leads to:
// nothing is known of o, or it is a variable of a function that never calls
// this one.
func (a *flow) outOfReach(o *origin) bool {
	if o.kind == originUnknown {
		return true
	}

	return o.kind == originAlloc && !a.owns(o) && !a.p.isAbove(o.site.Parent(), a.fn)
}

// clobber marks the objects of this function that code given vs can reach.
func (a *flow) clobber(vs vals) {
	a.reach(vs, func(r ref) {
		if r.origin.kind == originAlloc && !a.clobbered[r.origin] {
			a.clobbered[r.origin] = true
			a.changed, a.held = true, nil
		}
	})
}

func (a *flow) clobberArgs(s *site) {
	var given vals
	for _, arg := range argsOf(s) {
		given = append(given, a.of(arg)...)
	}

	a.clobber(given)
}

// reach calls visit for vs and for what the objects of this function among
// them hold, directly or not.
func (a *flow) reach(vs vals, visit func(ref)) {
	seen := make(map[*origin]bool)

	var walk func(vs vals)

	walk = func(vs vals) {
		for _, v := range vs {
			visit(v.ref)

			if !a.owns(v.origin) || seen[v.origin] {
				continue
			}

			seen[v.origin] = true

			_, closure := v.origin.site.(*ssa.MakeClosure)

			for _, c := range a.cells[v.origin] {
				switch {
				case !c.stores || c.flat:
				case closure && a.owns(c.val.origin) && !isAssigned(c.src):
					// Code given the closure can read the variable at most.
					for _, held := range a.cells[c.val.origin] {
						if held.stores && !held.flat {
							walk(vals{{ref: held.val}})
						}
					}
				default:
					walk(vals{{ref: c.val}})
				}
			}
		}
	}
	walk(vs)
}

// isAssigned reports whether a closure capturing the variable at addr, or one
// it makes in turn, may assign it.
func isAssigned(addr ssa.Value) bool {
	for _, instr := range *addr.Referrers() {
		mc, ok := instr.(*ssa.MakeClosure)
		if !ok {
			continue
		}

		for i, b := range mc.Bindings {
			if b == addr && isChanged(mc.Fn.(*ssa.Function).FreeVars[i]) {
				return true
			}
		}
	}

	return false
}

// isChanged reports whether addr is used for more than reading what is there.
func isChanged(addr ssa.Value) bool {
	for _, instr := range *addr.Referrers() {
		switch instr := instr.(type) {
		case *ssa.UnOp, *ssa.DebugRef:
		case *ssa.FieldAddr:
			if isChanged(instr) {
				return true
			}
		case *ssa.MakeClosure:
			if isAssigned(addr) {
				return true
			}
		default:
			return true
		}
	}

	return false
}

// owns reports whether o is an object made while this function runs.
func (a *flow) owns(o *origin) bool { return o.kind == originAlloc && o.site.Parent() == a.fn }

func (a *flow) transferBuiltin(call ssa.CallInstruction, name string) {
	args := call.Common().Args

	switch name {
	case "append":
		if call.Value() == nil {
			return
		}

		grown := a.made(call, call.Value().Type(), false)

		result := slices.Clone(a.of(args[0]))
		result.addAll(grown, false)
		a.set(call.Value(), result.asAlternatives(), false)

		// Spread strings have no elements to follow.
		if len(args) > 1 && !pointsNowhere(args[1].Type()) {
			e := indexElem(args[1].Type())
			a.store(a.steps(result.asAlternatives(), e), a.load(a.of(args[1]), e, call), call, nil)
		}

		// What the old array held is copied to a new one.
		held := a.load(a.of(args[0]), indexElem(args[0].Type()), call)
		if len(held) > 0 {
			a.store(a.steps(grown, indexElem(args[0].Type())), held, call, nil)
		}
	case "copy":
		if !pointsNowhere(args[1].Type()) {
			e := indexElem(args[1].Type())
			a.store(a.steps(a.of(args[0]), e), a.load(a.of(args[1]), e, call), call, nil)
		}
	case "ssa:wrapnilchk":
		if call.Value() != nil {
			a.set(call.Value(), a.of(args[0]), false)
		}
	case "recover":
		a.setExternal(call, false)
	}
}
