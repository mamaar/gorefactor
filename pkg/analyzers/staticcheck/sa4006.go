package staticcheck

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/deadstore"
)

// SA4006 reports the computed values that are never read. Unlike ineffassign it
// leaves alone what only names something that exists: a constant, a local, a
// function or a new composite value.
var SA4006 = &analysis.Analyzer{
	Name:     "SA4006",
	Doc:      "values that are computed and never used",
	Requires: []*analysis.Analyzer{deadstore.Analyzer},
	Run:      unusedValues,
}

func unusedValues(pass *analysis.Pass) (any, error) {
	computed := computedTargets(pass)

	for _, s := range pass.ResultOf[deadstore.Analyzer].([]deadstore.Store) {
		if computed[s.Name] {
			pass.Reportf(s.Name.Pos(), "this value of %s is never used", s.Name.Name)
		}
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// computedTargets returns the targets of the statements that compute what they
// assign.
func computedTargets(pass *analysis.Pass) map[*ast.Ident]bool {
	found := make(map[*ast.Ident]bool)

	add := func(target ast.Expr) {
		if id, ok := ast.Unparen(target).(*ast.Ident); ok {
			found[id] = true
		}
	}

	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.IncDecStmt:
				add(n.X)
			case *ast.AssignStmt:
				for i, target := range n.Lhs {
					plain := n.Tok == token.ASSIGN || n.Tok == token.DEFINE
					if plain && len(n.Rhs) == len(n.Lhs) && !computes(pass, n.Rhs[i]) {
						continue
					}

					add(target)
				}
			}

			return true
		})
	}

	return found
}

func computes(pass *analysis.Pass, e ast.Expr) bool {
	if tv := pass.TypesInfo.Types[e]; tv.Value != nil || tv.IsNil() {
		return false
	}

	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		return isPackageVar(pass.TypesInfo.Uses[e])
	case *ast.SelectorExpr:
		_, function := pass.TypesInfo.Uses[e.Sel].(*types.Func)

		return !function
	case *ast.CompositeLit, *ast.FuncLit:
		return false
	case *ast.UnaryExpr:
		_, literal := ast.Unparen(e.X).(*ast.CompositeLit)

		return e.Op != token.AND || !literal
	case *ast.CallExpr:
		if fun, ok := ast.Unparen(e.Fun).(*ast.Ident); ok && pass.TypesInfo.Uses[fun] == types.Universe.Lookup("new") {
			return false
		}

		// Converting to the type a value has computes nothing.
		if len(e.Args) == 1 && pass.TypesInfo.Types[e.Fun].IsType() {
			arg := e.Args[0]
			if pass.TypesInfo.Types[arg].IsNil() || types.Identical(pass.TypesInfo.TypeOf(e), pass.TypesInfo.TypeOf(arg)) {
				return computes(pass, arg)
			}
		}
	}

	return true
}

func isPackageVar(obj types.Object) bool {
	v, ok := obj.(*types.Var)

	return ok && v.Parent() == v.Pkg().Scope()
}
