// Package intrange finds loops that can range over an integer.
package intrange

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/mamaar/gorefactor/pkg/analyzers/loopvar"
)

// Analyzer reports loops that count from 0 to a bound the body leaves alone,
// and loops over the length of a slice or array.
var Analyzer = &analysis.Analyzer{
	Name: "intrange",
	Doc:  "detects loops that can range over an integer",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		if !loopvar.PerIteration(pass, file) {
			continue
		}

		ast.Inspect(file, func(n ast.Node) bool {
			switch loop := n.(type) {
			case *ast.ForStmt:
				if counts(pass.TypesInfo, loop) {
					pass.Reportf(loop.Pos(), "loop can range over an integer")
				}
			case *ast.RangeStmt:
				checkLength(pass, loop)
			}

			return true
		})
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// counts reports whether loop visits 0 to bound-1 for a bound that stays the same.
func counts(info *types.Info, loop *ast.ForStmt) bool {
	init, ok := loop.Init.(*ast.AssignStmt)
	if !ok || len(init.Lhs) != 1 || (init.Tok != token.DEFINE && init.Tok != token.ASSIGN) {
		return false
	}

	i, ok := init.Lhs[0].(*ast.Ident)
	if !ok || !isLiteralZero(info, init.Rhs[0]) {
		return false
	}

	obj := info.ObjectOf(i)
	isI := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)

		return ok && info.ObjectOf(id) == obj
	}

	cond, ok := loop.Cond.(*ast.BinaryExpr)
	if !ok {
		return false
	}

	var bound ast.Expr

	switch {
	case cond.Op == token.LSS && isI(cond.X):
		bound = cond.Y
	case cond.Op == token.GTR && isI(cond.Y):
		bound = cond.X
	// i <= n is a range over n+1, which only a constant n makes plain.
	case cond.Op == token.LEQ && isI(cond.X) && info.Types[cond.Y].Value != nil:
		bound = cond.Y
	default:
		return false
	}

	if !addsOne(info, loop.Post, isI) {
		return false
	}

	read := places(info, bound)
	read[place(info, i)] = true

	return !writes(info, loop.Body, read)
}

// isLiteralZero reports whether e is 0, or a conversion of it. A named constant
// that is zero says where the loop starts.
func isLiteralZero(info *types.Info, e ast.Expr) bool {
	if conv, ok := e.(*ast.CallExpr); ok && info.Types[conv.Fun].IsType() {
		e = conv.Args[0]
	}

	_, literal := e.(*ast.BasicLit)

	return literal && isConst(info, e, 0)
}

func isConst(info *types.Info, e ast.Expr, want int64) bool {
	v := info.Types[e].Value

	return v != nil && v.Kind() == constant.Int && constant.Compare(v, token.EQL, constant.MakeInt64(want))
}

// addsOne reports whether post is i++, i += 1, i = i + 1 or i = 1 + i.
func addsOne(info *types.Info, post ast.Stmt, isI func(ast.Expr) bool) bool {
	switch p := post.(type) {
	case *ast.IncDecStmt:
		return p.Tok == token.INC && isI(p.X)
	case *ast.AssignStmt:
		if len(p.Lhs) != 1 || !isI(p.Lhs[0]) {
			return false
		}

		if p.Tok == token.ADD_ASSIGN {
			return isConst(info, p.Rhs[0], 1)
		}

		sum, ok := p.Rhs[0].(*ast.BinaryExpr)

		return ok && p.Tok == token.ASSIGN && sum.Op == token.ADD &&
			(isI(sum.X) && isConst(info, sum.Y, 1) || isI(sum.Y) && isConst(info, sum.X, 1))
	}

	return false
}

// place names the storage e reads or writes, or returns "". All elements of a
// slice, array or map share one name.
func place(info *types.Info, e ast.Expr) string {
	var prefix, suffix string

	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		if v, ok := info.ObjectOf(e).(*types.Var); ok {
			return fmt.Sprintf("%p", v)
		}

		return ""
	case *ast.SelectorExpr:
		prefix, suffix = place(info, e.X), "."+e.Sel.Name
	case *ast.IndexExpr:
		prefix, suffix = place(info, e.X), "[]"
	case *ast.StarExpr:
		prefix, suffix = place(info, e.X), "*"
	}

	if prefix == "" {
		return ""
	}

	return prefix + suffix
}

// places returns the names of all storage that e reads.
func places(info *types.Info, e ast.Expr) map[string]bool {
	read := make(map[string]bool)

	ast.Inspect(e, func(n ast.Node) bool {
		if sub, ok := n.(ast.Expr); ok && place(info, sub) != "" {
			read[place(info, sub)] = true
		}

		return true
	})

	return read
}

// writes reports whether body assigns to one of the places. Adding to a map
// changes its length.
func writes(info *types.Info, body *ast.BlockStmt, read map[string]bool) bool {
	written := func(e ast.Expr) bool {
		if e == nil {
			return false
		}

		if index, ok := ast.Unparen(e).(*ast.IndexExpr); ok {
			if _, isMap := info.TypeOf(index.X).Underlying().(*types.Map); isMap && read[place(info, index.X)] {
				return true
			}
		}

		return read[place(info, e)]
	}

	found := false

	ast.Inspect(body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			found = found || slices.ContainsFunc(s.Lhs, written)
		case *ast.IncDecStmt:
			found = found || written(s.X)
		case *ast.RangeStmt:
			found = found || s.Tok == token.ASSIGN && (written(s.Key) || written(s.Value))
		}

		return !found
	})

	return found
}

// checkLength reports range len(x) over a slice or array x, which can range
// over x itself.
func checkLength(pass *analysis.Pass, loop *ast.RangeStmt) {
	call, ok := loop.X.(*ast.CallExpr)
	if !ok || loop.Value != nil {
		return
	}

	if b, ok := typeutil.Callee(pass.TypesInfo, call).(*types.Builtin); !ok || b.Name() != "len" {
		return
	}

	x, ok := call.Args[0].(*ast.Ident)
	if !ok {
		return
	}

	switch pass.TypesInfo.TypeOf(x).Underlying().(type) {
	case *types.Slice, *types.Array:
		at := loop.Range
		if loop.Key != nil {
			at = loop.Key.Pos()
		}

		pass.Reportf(at, "loop can range over %s instead of its length", x.Name)
	}
}
