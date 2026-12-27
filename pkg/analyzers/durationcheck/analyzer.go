// Package durationcheck finds products of two durations.
package durationcheck

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

// Analyzer reports multiplications of a time.Duration by another, which is off
// by a factor of a unit. A literal, an untyped constant or a converted number
// is a count, not a duration.
var Analyzer = &analysis.Analyzer{
	Name: "durationcheck",
	Doc:  "detects multiplications of two time.Durations",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BinaryExpr:
				if n.Op == token.MUL {
					check(pass, n, n.X, n.Y)
				}
			case *ast.AssignStmt:
				if n.Tok == token.MUL_ASSIGN {
					check(pass, n, n.Lhs[0], n.Rhs[0])
				}
			}

			return true
		})
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

func check(pass *analysis.Pass, at ast.Node, x, y ast.Expr) {
	for _, e := range []ast.Expr{x, y} {
		if !isDuration(pass.TypesInfo.TypeOf(e)) || isCount(pass.TypesInfo, e) {
			return
		}
	}

	pass.ReportRangef(at, "multiplication of durations: %s * %s", types.ExprString(x), types.ExprString(y))
}

func isDuration(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}

	obj := named.Obj()

	return obj.Name() == "Duration" && obj.Pkg() != nil && obj.Pkg().Path() == "time"
}

// isCount reports whether e has the type of a duration only so that it can be
// multiplied with one.
func isCount(info *types.Info, e ast.Expr) bool {
	switch e := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		return true
	case *ast.Ident:
		return isUntypedConst(info.Uses[e])
	case *ast.SelectorExpr:
		return isUntypedConst(info.Uses[e.Sel])
	case *ast.UnaryExpr:
		return isCount(info, e.X)
	case *ast.BinaryExpr:
		// A shifted constant takes its type from where it stands.
		if e.Op == token.SHL || e.Op == token.SHR {
			return isCount(info, e.X)
		}

		return isCount(info, e.X) && isCount(info, e.Y)
	case *ast.CallExpr:
		return info.Types[e.Fun].IsType() && (!isDuration(info.TypeOf(e.Args[0])) || isCount(info, e.Args[0]))
	}

	return false
}

func isUntypedConst(obj types.Object) bool {
	c, ok := obj.(*types.Const)
	if !ok {
		return false
	}

	basic, ok := c.Type().(*types.Basic)

	return ok && basic.Info()&types.IsUntyped != 0
}
