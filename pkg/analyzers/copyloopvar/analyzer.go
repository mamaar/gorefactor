// Package copyloopvar finds copies of loop variables that Go 1.22 makes pointless.
package copyloopvar

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/loopvar"
)

// Analyzer reports copies such as x := x at the top of a loop that declares x.
var Analyzer = &analysis.Analyzer{
	Name: "copyloopvar",
	Doc:  "detects copies of per-iteration loop variables",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		if !loopvar.PerIteration(pass, file) {
			continue
		}

		ast.Inspect(file, func(n ast.Node) bool {
			switch loop := n.(type) {
			case *ast.RangeStmt:
				if loop.Tok == token.DEFINE {
					check(pass, loop.Body, loop.Key, loop.Value)
				}
			case *ast.ForStmt:
				if init, ok := loop.Init.(*ast.AssignStmt); ok && init.Tok == token.DEFINE {
					check(pass, loop.Body, init.Lhs...)
				}
			}

			return true
		})
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// check reports the statements of body that declare a variable as a copy of the
// loop variable of the same name.
func check(pass *analysis.Pass, body *ast.BlockStmt, declared ...ast.Expr) {
	vars := make(map[types.Object]bool, len(declared))

	for _, e := range declared {
		if id, ok := e.(*ast.Ident); ok && pass.TypesInfo.Defs[id] != nil {
			vars[pass.TypesInfo.Defs[id]] = true
		}
	}

	for _, stmt := range body.List {
		assign, ok := stmt.(*ast.AssignStmt)
		if !ok || assign.Tok != token.DEFINE || len(assign.Lhs) != len(assign.Rhs) {
			continue
		}

		for i, rhs := range assign.Rhs {
			from, ok := rhs.(*ast.Ident)
			if !ok || !vars[pass.TypesInfo.Uses[from]] {
				continue
			}

			if to, ok := assign.Lhs[i].(*ast.Ident); ok && to.Name == from.Name {
				pass.Reportf(assign.Pos(), "copy of loop variable %s is not needed since Go 1.22", from.Name)
			}
		}
	}
}
