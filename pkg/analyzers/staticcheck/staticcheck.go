// Package staticcheck holds checks that staticcheck numbers, written from their
// documented behaviour, one analyzer for each number.
package staticcheck

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

// Analyzers holds every check, each to run on its own.
var Analyzers = []*analysis.Analyzer{
	QF1001, QF1002, QF1003, QF1004, QF1006, QF1008, QF1011, QF1012,
	S1002, S1017, S1029, S1034, S1038, S1039, S1040,
	SA1000, SA1001, SA1002, SA1003, SA1004, SA1005, SA1006, SA1007, SA1008,
	SA1010, SA1011, SA1012, SA1013, SA1016, SA1018, SA1019, SA1020, SA1021,
	SA1023, SA1024, SA1025, SA1026, SA1027, SA1029, SA1030, SA1031, SA1032,
	SA2001, SA2003, SA3001, SA4001, SA4003, SA4004, SA4006, SA4008, SA4009,
	SA4010, SA4011, SA4012, SA4013, SA4014, SA4015, SA4016, SA4017, SA4019,
	SA4022, SA4024, SA4025, SA4026, SA4027, SA4028, SA4029, SA4030, SA4032,
	SA5000, SA5001, SA5002, SA5003, SA5004, SA5005, SA5007, SA5008, SA5012,
	SA6003, SA9001, SA9002, SA9003, SA9004, SA9005, SA9007, SA9008, SA9009,
	SA9010,
	ST1005, ST1012, ST1019, ST1023,
}

// newCheck returns an analyzer that shows visit every node of the package.
func newCheck(name, doc string, visit func(*analysis.Pass, ast.Node)) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name: name,
		Doc:  doc,
		Run: func(pass *analysis.Pass) (any, error) {
			for _, file := range pass.Files {
				ast.Inspect(file, func(n ast.Node) bool {
					if n != nil {
						visit(pass, n)
					}

					return true
				})
			}

			return nil, nil //nolint:nilnil // an analyzer without a result
		},
	}
}

// inFunctions shows visit the nodes inside the declared functions.
func inFunctions(visit func(*analysis.Pass, ast.Node)) func(*analysis.Pass, ast.Node) {
	return func(pass *analysis.Pass, n ast.Node) {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			return
		}

		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if n != nil {
				visit(pass, n)
			}

			return true
		})
	}
}

// callee returns the full name of the function that call names, such as
// "strings.Index" or "(*log.Logger).Fatal", else "".
func callee(pass *analysis.Pass, call *ast.CallExpr) string {
	fn, ok := typeutil.Callee(pass.TypesInfo, call).(*types.Func)
	if !ok {
		return ""
	}

	return fn.FullName()
}

func inTest(pass *analysis.Pass, pos token.Pos) bool {
	return strings.HasSuffix(pass.Fset.PositionFor(pos, false).Filename, "_test.go")
}

// comparedWith returns the source of what e compares with ==, alone or in
// alternatives joined by ||, if it is one expression that calls nothing.
func comparedWith(e ast.Expr) (string, bool) {
	b, ok := ast.Unparen(e).(*ast.BinaryExpr)
	if !ok {
		return "", false
	}

	switch b.Op {
	case token.LOR:
		left, ok := comparedWith(b.X)
		right, also := comparedWith(b.Y)

		return left, ok && also && left == right
	case token.EQL:
		x := ast.Unparen(b.X)
		if _, constant := x.(*ast.BasicLit); constant || !inert(x) || !inert(b.Y) {
			return "", false
		}

		return types.ExprString(x), true
	}

	return "", false
}

// inert reports whether evaluating e calls and receives nothing.
func inert(e ast.Expr) bool {
	inert := true

	ast.Inspect(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			inert = false
		case *ast.UnaryExpr:
			inert = inert && n.Op != token.ARROW
		}

		return inert
	})

	return inert
}
