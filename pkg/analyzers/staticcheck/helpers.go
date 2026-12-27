package staticcheck

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

// callCheck returns an analyzer that shows visit every call of a function or
// method whose arguments stand for its parameters, with its full name.
func callCheck(name, doc string, visit func(pass *analysis.Pass, call *ast.CallExpr, fn string)) *analysis.Analyzer {
	return newCheck(name, doc, func(pass *analysis.Pass, n ast.Node) {
		if call, ok := n.(*ast.CallExpr); ok && !shifted(pass, call) {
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

// writes returns how often the statements below root give v a value or hand out
// its address.
func writes(pass *analysis.Pass, root ast.Node, v types.Object) int {
	n := 0
	count := func(e ast.Expr) {
		if id, ok := ast.Unparen(e).(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == v {
			n++
		}
	}

	ast.Inspect(root, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			for _, lhs := range node.Lhs {
				count(lhs)
			}
		case *ast.ValueSpec:
			for _, name := range node.Names {
				count(name)
			}
		case *ast.RangeStmt:
			count(node.Key)
			count(node.Value)
		case *ast.IncDecStmt:
			count(node.X)
		case *ast.UnaryExpr:
			if node.Op == token.AND {
				count(node.X)
			}
		case *ast.SelectorExpr:
			// A pointer method takes the address by itself.
			if takesAddress(pass, node) {
				count(node.X)
			}
		}

		return true
	})

	return n
}

// isNamed reports whether t is the type of that name in the package of path.
func isNamed(t types.Type, path, name string) bool {
	named, ok := types.Unalias(t).(*types.Named)

	return ok && named.Obj().Name() == name && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == path
}

func isBuiltin(pass *analysis.Pass, call *ast.CallExpr, name string) bool {
	id, ok := ast.Unparen(call.Fun).(*ast.Ident)

	return ok && pass.TypesInfo.Uses[id] == types.Universe.Lookup(name)
}

// onlyValue returns what defines the local variable that id names, if nothing
// else writes to it, else nil. With more results than one it is the call.
func onlyValue(pass *analysis.Pass, id *ast.Ident) ast.Expr {
	v := pass.TypesInfo.Uses[id]
	if v == nil || v.Pkg() == nil || v.Parent() == v.Pkg().Scope() {
		return nil
	}

	var value ast.Expr

	for _, file := range pass.Files {
		if file.FileStart > v.Pos() || file.FileEnd < v.Pos() {
			continue
		}

		if writes(pass, file, v) != 1 {
			return nil
		}

		ast.Inspect(file, func(n ast.Node) bool {
			if a, ok := n.(*ast.AssignStmt); ok && a.Tok == token.DEFINE {
				for i, lhs := range a.Lhs {
					if def, ok := lhs.(*ast.Ident); ok && pass.TypesInfo.Defs[def] == v {
						value = a.Rhs[min(i, len(a.Rhs)-1)]
					}
				}
			}

			return value == nil
		})
	}

	return value
}

// takesAddress reports whether sel names a pointer method of a value.
func takesAddress(pass *analysis.Pass, sel *ast.SelectorExpr) bool {
	selection := pass.TypesInfo.Selections[sel]
	if selection == nil || selection.Kind() != types.MethodVal {
		return false
	}

	_, wants := selection.Obj().(*types.Func).Signature().Recv().Type().(*types.Pointer)
	_, has := selection.Recv().Underlying().(*types.Pointer)

	return wants && !has
}

// shifted reports whether the arguments of call are not one for each parameter:
// it takes the receiver first, or the results of another call.
func shifted(pass *analysis.Pass, call *ast.CallExpr) bool {
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if s := pass.TypesInfo.Selections[sel]; s != nil && s.Kind() == types.MethodExpr {
			return true
		}
	}

	if len(call.Args) != 1 {
		return false
	}

	_, spread := pass.TypesInfo.TypeOf(call.Args[0]).(*types.Tuple)

	return spread
}
