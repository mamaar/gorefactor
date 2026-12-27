// Package makezero finds appends to slices made with a length.
package makezero

import (
	"go/ast"
	"go/constant"
	"go/types"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

// Analyzer reports appends to a variable that was given a slice of nonzero
// length and no capacity by make, whose zero elements the append keeps.
var Analyzer = &analysis.Analyzer{
	Name: "makezero",
	Doc:  "detects appends to slices made with a length",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		check(pass, file)
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// check follows the variables of file in source order.
func check(pass *analysis.Pass, file *ast.File) {
	info := pass.TypesInfo
	long := make(map[types.Object]bool)

	assign := func(lhs, rhs ast.Expr) {
		id, ok := lhs.(*ast.Ident)
		if !ok {
			return
		}

		switch r := rhs.(type) {
		case *ast.CallExpr:
			if makesLength(info, r) {
				long[info.ObjectOf(id)] = true
			}
		case *ast.SliceExpr:
			// x = x[:0] empties x.
			if x, ok := r.X.(*ast.Ident); ok && info.Uses[x] == info.ObjectOf(id) && r.High != nil && isZero(info, r.High) {
				delete(long, info.ObjectOf(id))
			}
		}
	}

	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) == len(n.Rhs) {
				for i := range n.Lhs {
					assign(n.Lhs[i], n.Rhs[i])
				}
			}
		case *ast.ValueSpec:
			if len(n.Names) == len(n.Values) {
				for i := range n.Names {
					assign(n.Names[i], n.Values[i])
				}
			}
		case *ast.CallExpr:
			if !isBuiltin(info, n, "append") {
				return true
			}

			if id, ok := n.Args[0].(*ast.Ident); ok && long[info.Uses[id]] {
				pass.Reportf(n.Pos(), "append to %s, which was made with a length", id.Name)
			}
		}

		return true
	})
}

func isBuiltin(info *types.Info, call *ast.CallExpr, name string) bool {
	b, ok := typeutil.Callee(info, call).(*types.Builtin)

	return ok && b.Name() == name
}

// makesLength reports whether call makes a slice that may not be empty. With a
// capacity as well, the length is taken to be meant.
func makesLength(info *types.Info, call *ast.CallExpr) bool {
	if !isBuiltin(info, call, "make") || len(call.Args) != 2 {
		return false
	}

	_, slice := info.TypeOf(call).Underlying().(*types.Slice)

	return slice && !isZero(info, call.Args[1])
}

func isZero(info *types.Info, e ast.Expr) bool {
	v := info.Types[e].Value

	return v != nil && constant.Sign(v) == 0
}
