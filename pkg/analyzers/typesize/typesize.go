// Package typesize tells which types have a size, which types.Sizes panics on
// otherwise.
package typesize

import "go/types"

// Known reports whether the size of t does not depend on a type parameter.
func Known(t types.Type) bool {
	if _, ok := types.Unalias(t).(*types.TypeParam); ok {
		return false
	}

	switch u := t.Underlying().(type) {
	case *types.Array:
		return Known(u.Elem())
	case *types.Struct:
		for field := range u.Fields() {
			if !Known(field.Type()) {
				return false
			}
		}
	}

	return true
}
