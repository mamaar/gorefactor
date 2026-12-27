// Package unconvert finds conversions to the type a value already has.
package unconvert

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

// Analyzer reports T(x) where x already has type T. Untyped operands take their
// type from the conversion, and converting a floating-point value rounds it, so
// neither counts.
var Analyzer = &analysis.Analyzer{
	Name: "unconvert",
	Doc:  "detects unnecessary type conversions",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	info := pass.TypesInfo

	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 || !info.Types[call.Fun].IsType() {
				return true
			}

			t := info.Types[call.Fun].Type
			if types.Identical(t, info.TypeOf(call.Args[0])) && !rounds(t) && !untyped(info, call.Args[0]) {
				pass.Reportf(call.Lparen, "unnecessary conversion")
			}

			return true
		})
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// rounds reports whether t, or a type a type parameter of constraint t may be,
// holds floating-point numbers.
func rounds(t types.Type) bool {
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return u.Info()&(types.IsFloat|types.IsComplex) != 0
	case *types.Interface:
		for embedded := range u.EmbeddedTypes() {
			if rounds(embedded) {
				return true
			}
		}
	}

	if union, ok := t.(*types.Union); ok {
		for term := range union.Terms() {
			if rounds(term.Type()) {
				return true
			}
		}
	}

	return false
}

// untyped reports whether e has no type of its own, whatever type it was given
// where it stands.
func untyped(info *types.Info, e ast.Expr) bool {
	var obj types.Object

	switch e := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		return true
	case *ast.Ident:
		obj = info.Uses[e]
	case *ast.SelectorExpr:
		obj = info.Uses[e.Sel]
	case *ast.UnaryExpr:
		return e.Op != token.AND && e.Op != token.ARROW && untyped(info, e.X)
	case *ast.BinaryExpr:
		switch e.Op {
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
			return true
		case token.SHL, token.SHR:
			return untyped(info, e.X)
		}

		return untyped(info, e.X) && untyped(info, e.Y)
	}

	switch obj := obj.(type) {
	case *types.Const:
		basic, ok := obj.Type().(*types.Basic)

		return ok && basic.Info()&types.IsUntyped != 0
	case *types.Nil:
		return true
	}

	return false
}
