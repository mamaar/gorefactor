// Package signatures lists the functions whose name and signature a package can
// change on its own.
package signatures

import (
	"go/ast"
	"go/types"
	"reflect"
	"slices"

	"golang.org/x/tools/go/analysis"
)

// Declaration is a function, a method or a method of an interface.
type Declaration struct {
	Name *ast.Ident
	Func *types.Func
	// Owner is the type of a method, nil for a function.
	Owner *types.Named
}

// String returns Func or Type.Method.
func (d Declaration) String() string {
	if d.Owner == nil {
		return d.Name.Name
	}

	return d.Owner.Obj().Name() + "." + d.Name.Name
}

// Exported reports whether other packages can name the declaration.
func (d Declaration) Exported() bool {
	return d.Name.IsExported() && (d.Owner == nil || d.Owner.Obj().Exported())
}

// Analyzer lists the declarations of each file that no interface of the
// package, or of one it imports, dictates. Of an interface declared in the file
// it is the interface's method that is listed, not its implementations.
var Analyzer = &analysis.Analyzer{
	Name:       "signatures",
	Doc:        "lists the declarations whose signature a package can change on its own",
	Run:        run,
	ResultType: reflect.TypeFor[Own](),
}

// Own holds Analyzer's result.
type Own map[*ast.File][]Declaration

func run(pass *analysis.Pass) (any, error) {
	imported := interfaces(pass.Pkg.Imports())
	all := interfaces(append([]*types.Package{pass.Pkg}, pass.Pkg.Imports()...))
	own := make(Own, len(pass.Files))

	for _, file := range pass.Files {
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				fn := pass.TypesInfo.Defs[decl.Name].(*types.Func)

				owner := Owner(fn)
				if owner == nil || !all.dictate(owner, fn.Name()) {
					own[file] = append(own[file], Declaration{decl.Name, fn, owner})
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					own[file] = append(own[file], interfaceMethods(pass, imported, spec)...)
				}
			}
		}
	}

	return own, nil
}

// Owner returns the type fn is a method of, or nil for a function.
func Owner(fn *types.Func) *types.Named {
	recv := fn.Signature().Recv()
	if recv == nil {
		return nil
	}

	t := types.Unalias(recv.Type())

	ptr, ok := t.(*types.Pointer)
	if ok {
		t = types.Unalias(ptr.Elem())
	}

	return t.(*types.Named)
}

func interfaceMethods(pass *analysis.Pass, imported byMethod, spec ast.Spec) []Declaration {
	typeSpec, ok := spec.(*ast.TypeSpec)
	if !ok {
		return nil
	}

	iface, ok := typeSpec.Type.(*ast.InterfaceType)
	if !ok {
		return nil
	}

	owner, ok := types.Unalias(pass.TypesInfo.Defs[typeSpec.Name].Type()).(*types.Named)
	if !ok {
		return nil
	}

	var methods []Declaration

	for _, field := range iface.Methods.List {
		for _, name := range field.Names {
			if !imported.dictate(owner, name.Name) {
				methods = append(methods, Declaration{name, pass.TypesInfo.Defs[name].(*types.Func), owner})
			}
		}
	}

	return methods
}

// byMethod holds interfaces by the names of the methods they are found by, so
// that only those with a method are matched against a type.
type byMethod map[string][]*types.TypeName

func interfaces(pkgs []*types.Package) byMethod {
	found := make(byMethod)

	for _, pkg := range pkgs {
		for _, name := range pkg.Scope().Names() {
			obj, ok := pkg.Scope().Lookup(name).(*types.TypeName)
			if !ok {
				continue
			}

			iface, ok := obj.Type().Underlying().(*types.Interface)
			if !ok {
				continue
			}

			for m := range iface.Methods() {
				// An unexported method is that of its package only.
				if m.Exported() || m.Pkg() == pkg {
					found[m.Name()] = append(found[m.Name()], obj)
				}
			}
		}
	}

	return found
}

// dictate reports whether one of the interfaces has method and is implemented by
// owner or a pointer to it.
func (b byMethod) dictate(owner *types.Named, method string) bool {
	return slices.ContainsFunc(b[method], func(obj *types.TypeName) bool {
		if obj == owner.Obj() {
			return false
		}

		iface := obj.Type().Underlying().(*types.Interface)

		return types.Implements(owner, iface) || types.Implements(types.NewPointer(owner), iface)
	})
}
