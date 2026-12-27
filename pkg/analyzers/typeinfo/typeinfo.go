// Package typeinfo answers what several analyzers ask of type information.
package typeinfo

import (
	"go/ast"
	"go/types"
	"slices"

	"golang.org/x/tools/go/types/typeutil"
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

	if named := namedTypes(iface); len(named) > 0 {
		return named[0].Underlying()
	}

	return iface
}

// namedTypes returns the types that iface and the interfaces in it name.
func namedTypes(iface *types.Interface) []types.Type {
	var found []types.Type

	add := func(t types.Type) {
		if inner, ok := t.Underlying().(*types.Interface); ok {
			found = append(found, namedTypes(inner)...)
		} else {
			found = append(found, t)
		}
	}

	for t := range iface.EmbeddedTypes() {
		union, ok := t.(*types.Union)
		if !ok {
			add(t)
			continue
		}

		for term := range union.Terms() {
			add(term.Type())
		}
	}

	return found
}

// IsInexact reports whether t is a floating-point or complex type.
func IsInexact(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)

	return ok && basic.Info()&(types.IsFloat|types.IsComplex) != 0
}

// MayBeNaN reports whether a value of t can be NaN: t is inexact, or a type
// parameter whose constraint does not name only other types.
func MayBeNaN(t types.Type) bool {
	if _, param := types.Unalias(t).(*types.TypeParam); !param {
		return IsInexact(t)
	}

	named := namedTypes(t.Underlying().(*types.Interface))

	return len(named) == 0 || slices.ContainsFunc(named, IsInexact)
}

// IsBuiltin reports whether call calls the builtin of this name.
func IsBuiltin(info *types.Info, call *ast.CallExpr, name string) bool {
	b, ok := typeutil.Callee(info, call).(*types.Builtin)

	return ok && b.Name() == name
}

// CalleeName returns the full name of the function or builtin that call names,
// such as "strings.Index" or "(*log.Logger).Fatal", else "".
func CalleeName(info *types.Info, call *ast.CallExpr) string {
	switch fn := typeutil.Callee(info, call).(type) {
	case *types.Func:
		return fn.FullName()
	case *types.Builtin:
		return fn.Name()
	}

	return ""
}
