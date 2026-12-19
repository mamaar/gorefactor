package analysis

import (
	"go/ast"
	"go/token"
	gotypes "go/types"

	"github.com/mamaar/gorefactor/pkg/types"
)

// markerMethods returns the positions of the interface methods that only tag a
// type: no parameters, no results, and every implementation in the workspace,
// promoted ones included, has an empty body. A tagged type is told apart by
// asserting the interface, which the method decides. A method of a generic
// interface is counted too: it cannot be judged here.
func markerMethods(ws *types.Workspace) map[token.Pos]bool {
	empty := make(map[*gotypes.Func]bool)

	eachTypedFile(ws, packageFiles, func(file *types.File, info *gotypes.Info) {
		if file.AST == nil {
			return
		}

		for _, decl := range file.AST.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Body == nil {
				continue
			}

			f, ok := info.Defs[fn.Name].(*gotypes.Func)
			if ok {
				empty[f] = len(fn.Body.List) == 0
			}
		}
	})

	var concrete []implementer

	markers := make(map[token.Pos]bool)

	for _, pkg := range ws.Packages {
		for _, tpkg := range []*gotypes.Package{pkg.TypesPkg, pkg.ExternalTestTypesPkg} {
			if tpkg == nil {
				continue
			}

			for _, name := range tpkg.Scope().Names() {
				tn, ok := tpkg.Scope().Lookup(name).(*gotypes.TypeName)
				if !ok || tn.IsAlias() {
					continue
				}

				named, ok := tn.Type().(*gotypes.Named)
				if !ok {
					continue
				}

				_, isInterface := named.Underlying().(*gotypes.Interface)
				if !isInterface {
					ptr := gotypes.NewPointer(named)
					concrete = append(concrete, implementer{ptr, gotypes.NewMethodSet(ptr)})
				}
			}
		}
	}

	eachNamedInterface(ws, func(named *gotypes.Named, iface *gotypes.Interface) {
		for i := range iface.NumExplicitMethods() {
			m := iface.ExplicitMethod(i)
			sig := m.Signature()

			if sig.Params().Len() == 0 && sig.Results().Len() == 0 && isMarker(named, iface, m, concrete, empty) {
				markers[m.Pos()] = true
			}
		}
	})

	return markers
}

// implementer is a pointer to a named non-interface type with its method set.
type implementer struct {
	ptr *gotypes.Pointer
	set *gotypes.MethodSet
}

// eachNamedInterface calls visit for each named interface type declared at the
// top level of the type-checked packages of ws.
func eachNamedInterface(ws *types.Workspace, visit func(*gotypes.Named, *gotypes.Interface)) {
	for _, pkg := range ws.Packages {
		if pkg.TypesPkg == nil {
			continue
		}

		scope := pkg.TypesPkg.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*gotypes.TypeName)
			if !ok {
				continue
			}

			named, ok := tn.Type().(*gotypes.Named)
			if !ok {
				continue
			}

			iface, ok := named.Underlying().(*gotypes.Interface)
			if ok {
				visit(named, iface)
			}
		}
	}
}

// isMarker reports whether the method m of iface has at least one
// implementation among types and all are empty. A generic type counts when it
// may implement iface for some type arguments.
func isMarker(named *gotypes.Named, iface *gotypes.Interface, m *gotypes.Func, types []implementer, empty map[*gotypes.Func]bool) bool {
	if named.TypeParams().Len() > 0 {
		return true
	}

	found := false

	for _, t := range types {
		sel := t.set.Lookup(m.Pkg(), m.Name())
		if sel == nil || !implements(t, iface) {
			continue
		}

		impl, ok := sel.Obj().(*gotypes.Func)
		if !ok {
			return false
		}

		if gotypes.IsInterface(impl.Signature().Recv().Type()) {
			continue // promoted from an embedded interface, whose implementations are judged
		}

		isEmpty, hasBody := empty[impl.Origin()]
		if !hasBody || !isEmpty {
			return false
		}

		found = true
	}

	return found
}

// implements reports whether t implements iface; for a generic type, whether
// it has a method of each name and shape of iface.
func implements(t implementer, iface *gotypes.Interface) bool {
	elem, _ := gotypes.Unalias(t.ptr.Elem()).(*gotypes.Named)
	if elem == nil || elem.TypeParams().Len() == 0 {
		return gotypes.Implements(t.ptr, iface)
	}

	for m := range iface.Methods() {
		sel := t.set.Lookup(m.Pkg(), m.Name())
		if sel == nil {
			return false
		}

		have, ok := sel.Obj().(*gotypes.Func)
		if !ok {
			return false
		}

		want, got := m.Signature(), have.Signature()
		if want.Params().Len() != got.Params().Len() || want.Results().Len() != got.Results().Len() || want.Variadic() != got.Variadic() {
			return false
		}
	}

	return true
}
