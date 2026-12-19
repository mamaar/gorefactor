package analysis

import (
	"go/token"
	gotypes "go/types"
	"strings"

	"github.com/mamaar/gorefactor/pkg/types"
)

// exposedInterfaces returns the positions of the named interface types of ws
// that the type of an exported package-level declaration reaches: through its
// signature, its exported and embedded fields, and the exported methods of the
// types met on the way. Test files declare no API.
func exposedInterfaces(ws *types.Workspace) map[token.Pos]bool {
	e := &exposure{ws: ws, named: make(map[*gotypes.Interface][]*gotypes.Named), seen: make(map[*gotypes.Named]bool), params: make(map[*gotypes.TypeParam]bool), out: make(map[token.Pos]bool)}

	eachNamedInterface(ws, func(n *gotypes.Named, iface *gotypes.Interface) {
		e.named[iface] = append(e.named[iface], n)
	})

	for _, pkg := range ws.Packages {
		if pkg.TypesPkg == nil {
			continue
		}

		scope := pkg.TypesPkg.Scope()
		for _, name := range scope.Names() {
			obj := scope.Lookup(name)
			if obj.Exported() && !strings.HasSuffix(ws.FileSet.Position(obj.Pos()).Filename, "_test.go") {
				e.reach(obj.Type())
			}
		}
	}

	return e.out
}

type exposure struct {
	ws *types.Workspace
	// named holds the named interface types by their underlying interface,
	// which a defined type shares with the type it is defined from.
	named map[*gotypes.Interface][]*gotypes.Named
	seen  map[*gotypes.Named]bool
	// params ends the walk of constraints that name their own parameter.
	params map[*gotypes.TypeParam]bool
	out    map[token.Pos]bool
}

func (e *exposure) reach(t gotypes.Type) {
	switch t := gotypes.Unalias(t).(type) {
	case *gotypes.Named:
		for arg := range t.TypeArgs().Types() {
			e.reach(arg)
		}

		origin := t.Origin()
		if e.seen[origin] || origin.Obj().Pkg() == nil {
			return
		}

		_, local := e.ws.ImportToPath[origin.Obj().Pkg().Path()]
		if !local {
			return
		}

		e.seen[origin] = true

		for m := range origin.Methods() {
			if m.Exported() {
				e.reach(m.Type())
			}
		}

		e.reach(origin.Underlying())
	case *gotypes.Interface:
		for _, n := range e.named[t] {
			e.out[n.Obj().Pos()] = true
		}

		for m := range t.ExplicitMethods() {
			e.reach(m.Type())
		}

		for i := range t.NumEmbeddeds() {
			e.reach(t.EmbeddedType(i))
		}
	case *gotypes.Struct:
		for f := range t.Fields() {
			if f.Exported() || f.Embedded() {
				e.reach(f.Type())
			}
		}
	case *gotypes.Pointer:
		e.reach(t.Elem())
	case *gotypes.Slice:
		e.reach(t.Elem())
	case *gotypes.Array:
		e.reach(t.Elem())
	case *gotypes.Chan:
		e.reach(t.Elem())
	case *gotypes.Map:
		e.reach(t.Key())
		e.reach(t.Elem())
	case *gotypes.Signature:
		e.reach(t.Params())
		e.reach(t.Results())

		for tp := range t.TypeParams().TypeParams() {
			e.reach(tp.Constraint())
		}
	case *gotypes.Tuple:
		for v := range t.Variables() {
			e.reach(v.Type())
		}
	case *gotypes.TypeParam:
		if e.params[t] {
			return
		}

		e.params[t] = true
		e.reach(t.Constraint())
	case *gotypes.Union:
		for i := range t.Len() {
			e.reach(t.Term(i).Type())
		}
	}
}
