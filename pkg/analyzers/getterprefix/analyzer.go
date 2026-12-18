// Package getterprefix finds getters whose name starts with Get.
package getterprefix

import (
	"fmt"
	"go/ast"
	"go/types"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// Analyzer reports methods GetX without parameters that return a value.
var Analyzer = &analysis.Analyzer{
	Name:     "getterprefix",
	Doc:      "detects getters named GetX instead of X",
	Requires: []*analysis.Analyzer{suppress.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				checkMethod(pass, decl)
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					checkInterface(pass, spec)
				}
			}
		}
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// checkMethod leaves out a method of an interface in this package or one it
// imports: the interface's own method is the one to rename.
func checkMethod(pass *analysis.Pass, decl *ast.FuncDecl) {
	if decl.Recv == nil {
		return
	}

	fn := pass.TypesInfo.Defs[decl.Name].(*types.Func)

	owner := ownerOf(fn)
	if satisfiesInterface(append([]*types.Package{pass.Pkg}, pass.Pkg.Imports()...), owner, fn.Name()) {
		return
	}

	checkGetter(pass, decl.Name, owner)
}

func checkInterface(pass *analysis.Pass, spec ast.Spec) {
	typeSpec, ok := spec.(*ast.TypeSpec)
	if !ok {
		return
	}

	iface, ok := typeSpec.Type.(*ast.InterfaceType)
	if !ok {
		return
	}

	owner, ok := types.Unalias(pass.TypesInfo.Defs[typeSpec.Name].Type()).(*types.Named)
	if !ok {
		return
	}

	for _, field := range iface.Methods.List {
		for _, name := range field.Names {
			if !satisfiesInterface(pass.Pkg.Imports(), owner, name.Name) {
				checkGetter(pass, name, owner)
			}
		}
	}
}

func checkGetter(pass *analysis.Pass, name *ast.Ident, owner *types.Named) {
	newName, ok := strings.CutPrefix(name.Name, "Get")

	first, _ := utf8.DecodeRuneInString(newName)
	if !ok || !unicode.IsUpper(first) || suppress.At(pass, name.Pos()) {
		return
	}

	signature := pass.TypesInfo.Defs[name].(*types.Func).Signature()
	if signature.Params().Len() > 0 || signature.Results().Len() == 0 || becomesStandard(newName, signature) {
		return
	}

	taken, _, _ := types.LookupFieldOrMethod(owner, true, pass.Pkg, newName)
	if taken != nil {
		return
	}

	pass.ReportRangef(name, "method %s.%s has a Get prefix: %s",
		owner.Obj().Name(), name.Name, renameAdvice(pass.Pkg, owner, name.Name, newName))
}

// renameAdvice holds the rename_method call, unless that tool refuses it: for a
// generic type or one in an external test package.
func renameAdvice(pkg *types.Package, owner *types.Named, oldName, newName string) string {
	if strings.HasSuffix(pkg.Name(), "_test") || owner.TypeParams().Len() > 0 {
		return "rename it to " + newName
	}

	return fmt.Sprintf(`rename it with rename_method {"type_name":%q,"method_name":%q,"new_method_name":%q,"package_path":%q}`,
		owner.Obj().Name(), oldName, newName, pkg.Path())
}

func ownerOf(fn *types.Func) *types.Named {
	t := types.Unalias(fn.Signature().Recv().Type())

	ptr, ok := t.(*types.Pointer)
	if ok {
		t = types.Unalias(ptr.Elem())
	}

	return t.(*types.Named)
}

// satisfiesInterface reports whether an interface declared in pkgs has method
// and is implemented by owner or a pointer to it.
func satisfiesInterface(pkgs []*types.Package, owner *types.Named, method string) bool {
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

// becomesStandard reports whether a method with this name and signature would
// implement fmt.Stringer or error.
func becomesStandard(name string, signature *types.Signature) bool {
	if name != "String" && name != "Error" {
		return false
	}

	return fmt.Sprint(signature.Results()) == "(string)"
}
