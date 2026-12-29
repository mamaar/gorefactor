package refactor

import (
	"go/ast"
	"go/token"
	"reflect"
)

// Occurrences returns the expressions within root written as expr, in the order
// they appear. sameName tells whether two names written alike mean the same.
func Occurrences(root ast.Node, expr ast.Expr, sameName func(a, b *ast.Ident) bool) []ast.Expr {
	var out []ast.Expr

	ast.Inspect(root, func(n ast.Node) bool {
		e, ok := n.(ast.Expr)
		if ok && sameSyntax(reflect.ValueOf(expr), reflect.ValueOf(e), sameName) {
			out = append(out, e)
			return false
		}

		return true
	})

	return out
}

// sameSyntax compares two parts of syntax trees, leaving positions aside.
func sameSyntax(a, b reflect.Value, sameName func(a, b *ast.Ident) bool) bool {
	if a.Type() != b.Type() {
		return false
	}

	switch x := a.Interface().(type) {
	case token.Pos:
		// Whether there is a "..." is all that a position tells.
		y, _ := reflect.TypeAssert[token.Pos](b)
		return x.IsValid() == y.IsValid()
	case *ast.Ident:
		y, _ := reflect.TypeAssert[*ast.Ident](b)
		return x == nil && y == nil || x != nil && y != nil && x.Name == y.Name && sameName(x, y)
	case *ast.Object, *ast.CommentGroup: //nolint:staticcheck // what a name means is for sameName
		return true
	}

	switch a.Kind() {
	case reflect.Pointer, reflect.Interface:
		if a.IsNil() || b.IsNil() {
			return a.IsNil() && b.IsNil()
		}

		return sameSyntax(a.Elem(), b.Elem(), sameName)
	case reflect.Struct:
		for i := range a.NumField() {
			if !sameSyntax(a.Field(i), b.Field(i), sameName) {
				return false
			}
		}
	case reflect.Slice:
		if a.Len() != b.Len() {
			return false
		}

		for i := range a.Len() {
			if !sameSyntax(a.Index(i), b.Index(i), sameName) {
				return false
			}
		}
	default:
		return a.Equal(b)
	}

	return true
}
