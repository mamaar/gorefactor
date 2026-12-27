// Package typeinfo answers what several analyzers ask of type information.
package typeinfo

import (
	"go/ast"
	"go/types"
)

// Holder returns the variable in whose own memory e lies, or nil.
func Holder(info *types.Info, e ast.Expr) *types.Var {
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		v, _ := info.ObjectOf(e).(*types.Var)

		return v
	case *ast.SelectorExpr:
		if s := info.Selections[e]; s != nil && s.Kind() == types.FieldVal && !s.Indirect() {
			return Holder(info, e.X)
		}
	case *ast.IndexExpr:
		if _, array := info.TypeOf(e.X).Underlying().(*types.Array); array {
			return Holder(info, e.X)
		}
	}

	return nil
}

// TakesAddress reports whether sel is a pointer method of an addressable value.
func TakesAddress(info *types.Info, sel *ast.SelectorExpr) bool {
	s := info.Selections[sel]
	if s == nil || s.Kind() != types.MethodVal {
		return false
	}

	_, pointerMethod := s.Obj().(*types.Func).Signature().Recv().Type().Underlying().(*types.Pointer)
	_, pointer := info.TypeOf(sel.X).Underlying().(*types.Pointer)

	return pointerMethod && !pointer
}

// SizeKnown reports whether the size of t does not depend on a type parameter,
// which types.Sizes panics on.
func SizeKnown(t types.Type) bool {
	if _, ok := types.Unalias(t).(*types.TypeParam); ok {
		return false
	}

	switch u := t.Underlying().(type) {
	case *types.Array:
		return SizeKnown(u.Elem())
	case *types.Struct:
		for field := range u.Fields() {
			if !SizeKnown(field.Type()) {
				return false
			}
		}
	}

	return true
}

// Core returns the underlying type of t, and of a type parameter that of the
// first type its constraint names, which is what ranging over it goes by.
func Core(t types.Type) types.Type {
	iface, ok := t.Underlying().(*types.Interface)
	if _, param := types.Unalias(t).(*types.TypeParam); !ok || !param {
		return t.Underlying()
	}

	if named := namedType(iface); named != nil {
		return named
	}

	return iface
}

// namedType returns the underlying type of the first type that iface or an
// interface in it names, or nil.
func namedType(iface *types.Interface) types.Type {
	for t := range iface.EmbeddedTypes() {
		if union, ok := t.(*types.Union); ok {
			t = union.Term(0).Type()
		}

		inner, ok := t.Underlying().(*types.Interface)
		if !ok {
			return t.Underlying()
		}

		if found := namedType(inner); found != nil {
			return found
		}
	}

	return nil
}
