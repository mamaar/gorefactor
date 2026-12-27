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

// Analyzer reports loops that count from 0 to a bound the body cannot change,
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

		for _, decl := range file.Decls {
			ast.Inspect(decl, func(n ast.Node) bool {
				switch loop := n.(type) {
				case *ast.ForStmt:
					if counts(pass, decl, loop) && !leavesValue(pass, decl, loop) {
						pass.Reportf(loop.Pos(), "loop can range over an integer")
					}
				case *ast.RangeStmt:
					checkLength(pass, loop)
				}

				return true
			})
		}
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// counts reports whether loop visits 0 to bound-1 for a bound that stays the same.
func counts(pass *analysis.Pass, decl ast.Decl, loop *ast.ForStmt) bool {
	info := pass.TypesInfo

	init, ok := loop.Init.(*ast.AssignStmt)
	if !ok || len(init.Lhs) != 1 || (init.Tok != token.DEFINE && init.Tok != token.ASSIGN) {
		return false
	}

	i, ok := init.Lhs[0].(*ast.Ident)
	if !ok || !isLiteralZero(info, init.Rhs[0]) {
		return false
	}

	obj := info.ObjectOf(i)
	// range takes integers only. A type parameter is left out, also when its
	// types share the underlying type that range needs.
	kind, ok := obj.Type().Underlying().(*types.Basic)
	if !ok || kind.Info()&types.IsInteger == 0 {
		return false
	}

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
	case cond.Op == token.LEQ && isI(cond.X) && belowMax(pass.TypesSizes, kind, info.Types[cond.Y].Value):
		bound = cond.Y
	default:
		return false
	}

	if !addsOne(info, loop.Post, isI) {
		return false
	}

	read := places(info, bound)
	read[place(info, i)] = true

	return !writes(info, loop.Body, read) && steady(info, decl, loop, bound)
}

// belowMax reports whether v is a constant that kind can still add one to.
func belowMax(sizes types.Sizes, kind *types.Basic, v constant.Value) bool {
	if v == nil {
		return false
	}

	bits := uint(sizes.Sizeof(kind)) * 8
	if kind.Info()&types.IsUnsigned == 0 {
		bits--
	}

	limit := constant.Shift(constant.MakeInt64(1), token.SHL, bits)

	return constant.Compare(v, token.LSS, constant.BinaryOp(limit, token.SUB, constant.MakeInt64(1)))
}

// leavesValue reports whether something may see the value that loop, one that
// counts, leaves in a variable it did not declare. range would leave another.
func leavesValue(pass *analysis.Pass, decl ast.Decl, loop *ast.ForStmt) bool {
	init := loop.Init.(*ast.AssignStmt)
	if init.Tok == token.DEFINE {
		return false
	}

	info := pass.TypesInfo
	obj := info.ObjectOf(init.Lhs[0].(*ast.Ident))

	if obj.Parent() == pass.Pkg.Scope() || isResult(info, decl, obj) {
		return true
	}

	isObj := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)

		return ok && info.Uses[id] == obj
	}

	mentions := func(e ast.Expr) bool {
		found := false

		ast.Inspect(e, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			found = found || ok && info.Uses[id] == obj

			return !found
		})

		return found
	}

	// Uses in a loop that starts by assigning obj, and writes to it, see nothing
	// that an earlier loop left there. A loop around this one is run again.
	harmless := make(map[ast.Node]bool)
	seen := false

	ast.Inspect(decl, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.ForStmt:
			a, ok := s.Init.(*ast.AssignStmt)
			if ok && slices.ContainsFunc(a.Lhs, isObj) && !slices.ContainsFunc(a.Rhs, mentions) &&
				(s == loop || loop.Pos() < s.Pos() || s.End() < loop.Pos()) {
				ast.Inspect(s, func(n ast.Node) bool {
					harmless[n] = true

					return true
				})
			}
		case *ast.AssignStmt:
			if s.Tok == token.ASSIGN {
				for _, lhs := range s.Lhs {
					harmless[lhs] = true
				}
			}
		case *ast.FuncLit:
			// A closure may run at any time.
			seen = seen || mentions(s)
		case *ast.Ident:
			seen = seen || info.Uses[s] == obj && !harmless[s]
		}

		return !seen
	})

	return seen
}

// isResult reports whether obj is a named result of a function in decl.
func isResult(info *types.Info, decl ast.Decl, obj types.Object) bool {
	found := false

	ast.Inspect(decl, func(n ast.Node) bool {
		if fn, ok := n.(*ast.FuncType); ok && fn.Results != nil {
			for _, field := range fn.Results.List {
				found = found || slices.ContainsFunc(field.Names, func(id *ast.Ident) bool {
					return info.Defs[id] == obj
				})
			}
		}

		return !found
	})

	return found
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

// writes reports whether body assigns to one of the places, or takes the address
// of one. Adding to a map changes its length.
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
		case *ast.UnaryExpr:
			found = found || s.Op == token.AND && written(s.X)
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
