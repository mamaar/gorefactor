package semantics

import (
	gotypes "go/types"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// originKind is what kind of object a location or value starts from.
type originKind uint8

const (
	originParam   originKind = iota + 1 // a parameter of the function, the receiver included
	originCapture                       // a variable the closure captures
	originGlobal
	originAlloc    // an object made by site, or by the function site calls
	originExternal // a result of the call site, whose code is not known
	originUnknown
)

// origin is the object an access path starts from. Parameters and captures are
// relative to a function; the others mean the same in all. Origins are
// interned, so equal ones are identical.
type origin struct {
	kind   originKind
	index  int // of the parameter, capture, result, or object among those a call makes
	global *ssa.Global
	site   ssa.Instruction
	typ    gotypes.Type // of the object, or nil when it stands for several
	// aggregate is set when the object is a struct or array held in place, not
	// a pointer or other reference.
	aggregate bool
}

type elemKind uint8

const (
	elemField elemKind = iota + 1
	elemIndex          // any element of a slice, array, map or channel
	elemKey            // any key of a map
	elemDeref          // what a pointer points to, as a whole
)

// elem is one step of an access path.
type elem struct {
	kind      elemKind
	field     *gotypes.Var // as declared, not of an instance
	owner     *gotypes.TypeName
	aggregate bool // as in origin, of what the step leads to
}

// path is a list of steps from an object to a part of what it holds. A field
// of what a pointer points to is a step from the pointer itself. Paths are
// interned, so equal ones are identical.
type path struct {
	parent *path
	elem   elem
	depth  int
	// open is set for the path that stands for this one and all that follow it:
	// a path that would repeat a field, as in a linked list, is cut there.
	open bool
}

// maxPathDepth bounds paths that repeat no field but nest deeply.
const maxPathDepth = 8

type pathKey struct {
	parent *path
	elem   elem
	open   bool
}

type pathTable struct {
	paths   map[pathKey]*path
	origins map[origin]*origin
}

// The paths without steps, and the origin of values nothing is known of.
var (
	rootPath      = &path{}
	openRoot      = &path{open: true}
	unknownOrigin = &origin{kind: originUnknown}
)

func newPathTable() *pathTable {
	return &pathTable{paths: make(map[pathKey]*path), origins: make(map[origin]*origin)}
}

// origin returns the interned origin equal to o.
func (t *pathTable) origin(o origin) *origin {
	have := t.origins[o]
	if have == nil {
		have = &o
		t.origins[o] = have
	}

	return have
}

func (t *pathTable) intern(k pathKey) *path {
	p := t.paths[k]
	if p == nil {
		p = &path{parent: k.parent, elem: k.elem, depth: k.parent.depth + 1, open: k.open}
		t.paths[k] = p
	}

	return p
}

// opened returns the path standing for p and all that follow it.
func (t *pathTable) opened(p *path) *path {
	switch {
	case p.open:
		return p
	case p == rootPath:
		return openRoot
	}

	return t.intern(pathKey{p.parent, p.elem, true})
}

// closed returns p itself of an opened path p.
func (t *pathTable) closed(p *path) *path {
	switch {
	case !p.open:
		return p
	case p == openRoot:
		return rootPath
	}

	return t.intern(pathKey{p.parent, p.elem, false})
}

// whole drops a last step to an aggregate as a whole: its parts are steps from
// the pointer.
func whole(p *path) *path {
	if !p.open && p.elem.kind == elemDeref && p.elem.aggregate {
		return p.parent
	}

	return p
}

func (t *pathTable) add(p *path, e elem) *path {
	if p.open {
		return p
	}

	if e.kind != elemDeref {
		p = whole(p)
	}

	if e.kind == elemField {
		for a := p; a.parent != nil; a = a.parent {
			if a.elem.field == e.field {
				return t.opened(a)
			}
		}
	}

	if p.depth == maxPathDepth {
		return t.opened(p)
	}

	return t.intern(pathKey{p, e, false})
}

// elems returns the steps of p, first to last.
func (p *path) elems() []elem {
	out := make([]elem, p.depth)
	for ; p.parent != nil; p = p.parent {
		out[p.depth-1] = p.elem
	}

	return out
}

// under returns the steps from q to p, or false when p does not start with q.
func (p *path) under(q *path) ([]elem, bool) {
	at := p
	for at.depth > q.depth {
		at = at.parent
	}

	if at != q {
		return nil, false
	}

	return p.elems()[q.depth:], true
}

func (p *path) hasIndex() bool {
	for ; p.parent != nil; p = p.parent {
		if p.elem.kind == elemIndex || p.elem.kind == elemKey {
			return true
		}
	}

	return false
}

// render writes p after the name of the object it starts from.
func (p *path) render(name string) string {
	elems := p.elems()

	var b strings.Builder

	b.WriteString(name)

	for i, e := range elems {
		switch e.kind {
		case elemField:
			b.WriteString("." + e.field.Name())
		case elemIndex:
			b.WriteString("[*]")
		case elemKey:
			b.WriteString("[key]")
		case elemDeref:
			s := "*" + b.String()
			if i < len(elems)-1 && elems[i+1].kind != elemDeref {
				s = "(" + s + ")"
			}

			b.Reset()
			b.WriteString(s)
		}
	}

	if p.open {
		b.WriteString("...")
	}

	return b.String()
}

func paramOrigin(fn *ssa.Function, i int) origin {
	t := fn.Params[i].Type()
	return origin{kind: originParam, index: i, typ: t, aggregate: isAggregate(t)}
}

func captureOrigin(fn *ssa.Function, i int) origin {
	t := fn.FreeVars[i].Type()
	return origin{kind: originCapture, index: i, typ: t, aggregate: isAggregate(t)}
}

// loc is a place in memory: the part of an object a path leads to.
type loc struct {
	origin *origin
	path   *path
}

// extend returns the place elems lead to from l without following pointers.
func (t *pathTable) extend(l loc, elems []elem) loc {
	for _, e := range elems {
		l.path = t.add(l.path, l.own(e))
	}

	return l
}

func (l loc) aggregate() bool {
	if l.path.parent == nil {
		return l.origin.aggregate
	}

	return l.path.elem.aggregate && !l.path.open
}

// ref is a value a pointer analysis can name: the address of a location, or
// what the location holds when the function starts, or the call that made it
// returns.
type ref struct {
	loc
	addr bool
}

// val is a ref a value may be, or always is when may is not set.
type val struct {
	ref
	may bool
}

// vals is what a value can be. It is empty for a value without a named origin,
// such as a constant.
type vals []val

// maxVals bounds the origins told apart for one value. tooMany stands for the rest.
const maxVals = 24

var tooMany = loc{unknownOrigin, openRoot}

// add adds v and reports whether that changed vs.
func (vs *vals) add(v val) bool {
	for i := range *vs {
		have := &(*vs)[i]
		if have.ref != v.ref {
			continue
		}

		if v.may && !have.may {
			have.may = true
			return true
		}

		return false
	}

	if len(*vs) > maxVals {
		return false
	}

	if len(*vs) == maxVals {
		v = val{loc: tooMany, may: true}
	}

	*vs = append(*vs, v)

	return true
}

func (vs *vals) addAll(more vals, may bool) bool {
	changed := false

	for _, v := range more {
		v.may = v.may || may
		if vs.add(v) {
			changed = true
		}
	}

	return changed
}

// asAlternatives marks vs as potential when there is more than one.
func (vs vals) asAlternatives() vals {
	if len(vs) < 2 {
		return vs
	}

	out := make(vals, len(vs))
	for i, v := range vs {
		v.may = true
		out[i] = v
	}

	return out
}

func isAggregate(t gotypes.Type) bool {
	switch t.Underlying().(type) {
	case *gotypes.Struct, *gotypes.Array:
		return true
	}

	return false
}

// pointsNowhere reports whether nothing can be changed through a value of type t.
func pointsNowhere(t gotypes.Type) bool {
	switch u := t.Underlying().(type) {
	case *gotypes.Basic:
		return u.Kind() != gotypes.UnsafePointer
	case *gotypes.Array:
		return pointsNowhere(u.Elem())
	case *gotypes.Struct:
		for f := range u.Fields() {
			if !pointsNowhere(f.Type()) {
				return false
			}
		}

		return true
	case *gotypes.Tuple:
		return u.Len() == 0
	}

	return false
}

// holdsNoPointer is pointsNowhere for a value, conversions to an interface seen
// through.
func holdsNoPointer(v ssa.Value) bool { return pointsNowhere(unboxed(v).Type()) }

// unboxed returns what v is before a conversion to an interface.
func unboxed(v ssa.Value) ssa.Value {
	mi, ok := v.(*ssa.MakeInterface)
	if ok {
		return mi.X
	}

	return v
}

// widened returns the open path of the first field p goes through.
func (t *pathTable) widened(p *path) *path {
	at := rootPath

	for _, e := range t.closed(p).elems() {
		at = t.add(at, e)
		if e.kind == elemField {
			break
		}
	}

	return t.opened(at)
}
