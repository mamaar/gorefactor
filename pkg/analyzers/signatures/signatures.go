// Package signatures lists the functions whose name and signature a package can
// change on its own.
package signatures

import (
	"go/ast"
	"go/types"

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

// Own returns the declarations of file that no interface of the package, or of
// one it imports, dictates. Of an interface declared in file it is the
// interface's method that is returned, not its implementations.
func Own(pass *analysis.Pass, file *ast.File) []Declaration {
	var own []Declaration

	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			fn := pass.TypesInfo.Defs[decl.Name].(*types.Func)

			owner := Owner(fn)
			if owner == nil || !dictated(append([]*types.Package{pass.Pkg}, pass.Pkg.Imports()...), owner, fn.Name()) {
				own = append(own, Declaration{decl.Name, fn, owner})
			}
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				own = append(own, interfaceMethods(pass, spec)...)
			}
		}
	}

	return own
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

func interfaceMethods(pass *analysis.Pass, spec ast.Spec) []Declaration {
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
			if !dictated(pass.Pkg.Imports(), owner, name.Name) {
				methods = append(methods, Declaration{name, pass.TypesInfo.Defs[name].(*types.Func), owner})
			}
		}
	}

	return methods
}

// dictated reports whether an interface declared in pkgs has method and is
// implemented by owner or a pointer to it.
func dictated(pkgs []*types.Package, owner *types.Named, method string) bool {
	for _, pkg := range pkgs {
		for _, name := range pkg.Scope().Names() {
			obj, ok := pkg.Scope().Lookup(name).(*types.TypeName)
			if !ok || obj == owner.Obj() {
				continue
			}

			iface, ok := obj.Type().Underlying().(*types.Interface)
			if !ok {
				continue
			}

			found, _, _ := types.LookupFieldOrMethod(iface, false, pkg, method)
			if found != nil && (types.Implements(owner, iface) || types.Implements(types.NewPointer(owner), iface)) {
				return true
			}
		}
	}

	return false
}
