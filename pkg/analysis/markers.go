package analysis

import (
	"go/ast"
	"go/token"
	gotypes "go/types"

	"github.com/mamaar/gorefactor/pkg/types"
)

// markerMethods returns the positions of the interface methods that only tag a
// type: no parameters, no results, and every implementation in the workspace
// has an empty body. A tagged type is told apart by asserting the interface,
// which the method decides. A method of a generic interface, or with a generic
// implementation, is counted too: those cannot be judged here.
func markerMethods(ws *types.Workspace) map[token.Pos]bool {
	impls := make(map[string][]implementation)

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
				impls[fn.Name.Name] = append(impls[fn.Name.Name], implementation{recv: f.Signature().Recv().Type(), empty: len(fn.Body.List) == 0})
			}
		}
	})

	markers := make(map[token.Pos]bool)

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
			if !ok {
				continue
			}

			for i := range iface.NumExplicitMethods() {
				m := iface.ExplicitMethod(i)
				sig := m.Signature()

				if sig.Params().Len() == 0 && sig.Results().Len() == 0 && isMarker(named, iface, impls[m.Name()]) {
					markers[m.Pos()] = true
				}
			}
		}
	}

	return markers
}

// implementation is a method declaration with a body.
type implementation struct {
	recv  gotypes.Type
	empty bool
}

// isMarker reports whether the implementations in impls, of one method name, that
// satisfy iface are at least one and all empty.
func isMarker(named *gotypes.Named, iface *gotypes.Interface, impls []implementation) bool {
	if named.TypeParams().Len() > 0 {
		return true
	}

	found := false

	for _, impl := range impls {
		base, ok := gotypes.Unalias(deref(impl.recv)).(*gotypes.Named)
		if !ok {
			continue
		}

		if base.TypeParams().Len() > 0 {
			return true
		}

		if !gotypes.Implements(gotypes.NewPointer(base), iface) {
			continue
		}

		if !impl.empty {
			return false
		}

		found = true
	}

	return found
}

func deref(t gotypes.Type) gotypes.Type {
	p, ok := t.(*gotypes.Pointer)
	if ok {
		return p.Elem()
	}

	return t
}
