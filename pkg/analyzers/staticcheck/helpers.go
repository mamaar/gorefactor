package staticcheck

import (
	"go/ast"
	"go/constant"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

// callCheck returns an analyzer that shows visit every call of a function or
// method, with its full name.
func callCheck(name, doc string, visit func(pass *analysis.Pass, call *ast.CallExpr, fn string)) *analysis.Analyzer {
	return newCheck(name, doc, func(pass *analysis.Pass, n ast.Node) {
		if call, ok := n.(*ast.CallExpr); ok {
			if fn := callee(pass, call); fn != "" {
				visit(pass, call, fn)
			}
		}
	})
}

// stringConstant returns the value of e if it is a constant string.
func stringConstant(pass *analysis.Pass, e ast.Expr) (string, bool) {
	v := pass.TypesInfo.Types[e].Value
	if v == nil || v.Kind() != constant.String {
		return "", false
	}

	return constant.StringVal(v), true
}

// intConstant returns the value of e if it is a constant integer.
func intConstant(pass *analysis.Pass, e ast.Expr) (int64, bool) {
	v := pass.TypesInfo.Types[e].Value
	if v == nil || v.Kind() != constant.Int {
		return 0, false
	}

	return constant.Int64Val(v)
}

// object returns what the name or qualified name e refers to, else nil.
func object(pass *analysis.Pass, e ast.Expr) types.Object {
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		return pass.TypesInfo.ObjectOf(e)
	case *ast.SelectorExpr:
		return pass.TypesInfo.Uses[e.Sel]
	}

	return nil
}

// qualified returns the package path and name of the package-level object that
// e names, such as "os.Kill", else "".
func qualified(pass *analysis.Pass, e ast.Expr) string {
	obj := object(pass, e)
	if obj == nil || obj.Pkg() == nil || obj.Parent() != obj.Pkg().Scope() {
		return ""
	}

	return obj.Pkg().Path() + "." + obj.Name()
}
