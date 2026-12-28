package srctext

import (
	"go/ast"
	"go/constant"
	"go/types"
)

// IsZeroExpr reports whether e is written as the zero value of its type: a
// zero constant, nil or an empty struct or array literal.
func IsZeroExpr(info *types.Info, e ast.Expr) bool {
	tv, ok := info.Types[e]
	if !ok {
		return false
	}

	if tv.IsNil() {
		return true
	}

	if tv.Value != nil {
		switch tv.Value.Kind() {
		case constant.Bool:
			return !constant.BoolVal(tv.Value)
		case constant.String:
			return constant.StringVal(tv.Value) == ""
		case constant.Int, constant.Float, constant.Complex:
			return constant.Sign(tv.Value) == 0
		}

		return false
	}

	lit, ok := e.(*ast.CompositeLit)
	if !ok || len(lit.Elts) != 0 {
		return false
	}

	switch tv.Type.Underlying().(type) {
	case *types.Struct, *types.Array:
		return true
	}

	return false
}

// ZeroExpr returns an expression for the zero value of t. render spells the
// types it has to name.
func ZeroExpr(t types.Type, render func(types.Type) (string, error)) (string, error) {
	_, ok := types.Unalias(t).(*types.TypeParam)
	if ok {
		s, err := render(t)
		return "*new(" + s + ")", err
	}

	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch {
		case u.Info()&types.IsBoolean != 0:
			return "false", nil
		case u.Info()&types.IsString != 0:
			return `""`, nil
		case u.Info()&types.IsNumeric != 0:
			return "0", nil
		case u.Kind() == types.Invalid:
			return render(t) // which has nothing to name, and can say so
		}

		return "nil", nil
	case *types.Struct, *types.Array:
		s, err := render(t)
		return s + "{}", err
	}

	return "nil", nil
}
