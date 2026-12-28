package navigation

import (
	gotypes "go/types"
)

// fit says how well obj suits what is expected.
func (c *checked) fit(obj gotypes.Object, e expectation) int {
	if e.selected {
		return selectedFit(obj)
	}

	switch obj := obj.(type) {
	case *gotypes.Nil:
		if e.want == nil {
			return fitsUnknown
		}

		if nilable(e.want) {
			return fitsCalled
		}

		return fitsNot
	case *gotypes.PkgName:
		return fitsUnknown
	case *gotypes.Builtin:
		return builtinFit(obj.Name(), e)
	case *gotypes.TypeName:
		// A conversion or the start of a literal.
		switch {
		case e.assigned || e.called && e.args > 1:
			return fitsNot
		case e.want == nil:
			return fitsUnknown
		case fitsType(obj.Type(), e.want):
			return fitsCalled
		}

		return fitsPoorly
	}

	t := obj.Type()
	if t == nil {
		return fitsUnknown
	}

	_, function := obj.(*gotypes.Func)
	sig, hasSignature := t.Underlying().(*gotypes.Signature)

	if e.called {
		if !hasSignature {
			return fitsNot
		}

		arity := e.args < 0 || sig.Params().Len() == e.args || sig.Variadic() && e.args >= sig.Params().Len()-1

		switch {
		case !arity:
			return fitsPoorly
		case e.want == nil:
			return fitsExactly
		case sig.Results().Len() > 0 && fitsType(sig.Results().At(0).Type(), e.want):
			return fitsExactly
		}

		return fitsPoorly
	}

	if e.assigned {
		v, ok := obj.(*gotypes.Var)

		switch {
		case !ok:
			return fitsNot
		case e.want != nil && !gotypes.AssignableTo(e.want, v.Type()):
			return fitsPoorly
		}

		return fitsExactly
	}

	switch {
	case e.measured:
		if measurable(t) {
			return fitsExactly
		}

		return fitsPoorly
	case e.ranged:
		if rangeable(t) {
			return fitsExactly
		}

		if hasSignature && sig.Results().Len() > 0 && rangeable(sig.Results().At(0).Type()) {
			return fitsCalled
		}

		return fitsPoorly
	case e.statement:
		// Calls are statements; a variable alone is the start of one.
		if function {
			return fitsCalled
		}

		return fitsUnknown
	case e.want == nil:
		return fitsUnknown
	case fitsType(t, e.want):
		return fitsExactly
	case hasSignature && sig.Results().Len() > 0 && fitsType(sig.Results().At(0).Type(), e.want):
		return fitsCalled
	}

	return fitsPoorly
}

func fitsType(t, want gotypes.Type) bool {
	b, ok := t.(*gotypes.Basic)
	if ok && b.Kind() == gotypes.Invalid {
		return false
	}

	return gotypes.AssignableTo(t, want)
}

func nilable(t gotypes.Type) bool {
	switch t.Underlying().(type) {
	case *gotypes.Pointer, *gotypes.Slice, *gotypes.Map, *gotypes.Chan, *gotypes.Signature, *gotypes.Interface:
		return true
	}

	return false
}

func measurable(t gotypes.Type) bool {
	switch u := t.Underlying().(type) {
	case *gotypes.Slice, *gotypes.Array, *gotypes.Map, *gotypes.Chan:
		return true
	case *gotypes.Basic:
		return u.Info()&gotypes.IsString != 0
	}

	return false
}

func rangeable(t gotypes.Type) bool {
	switch u := t.Underlying().(type) {
	case *gotypes.Slice, *gotypes.Array, *gotypes.Map, *gotypes.Chan:
		return true
	case *gotypes.Basic:
		return u.Info()&(gotypes.IsString|gotypes.IsInteger) != 0
	case *gotypes.Signature:
		// An iterator.
		return u.Params().Len() == 1 && u.Results().Len() == 0
	}

	return false
}

// builtinFit goes by what the builtin gives.
func builtinFit(name string, e expectation) int {
	if e.want == nil {
		return fitsUnknown
	}

	var gives bool

	switch name {
	case "len", "cap", "copy":
		b, ok := e.want.Underlying().(*gotypes.Basic)
		gives = ok && b.Info()&gotypes.IsInteger != 0
	case "append", "make":
		switch e.want.Underlying().(type) {
		case *gotypes.Slice, *gotypes.Map, *gotypes.Chan:
			gives = true
		}
	case "new":
		_, gives = e.want.Underlying().(*gotypes.Pointer)
	case "min", "max":
		_, gives = e.want.Underlying().(*gotypes.Basic)
	}

	if gives {
		return fitsCalled
	}

	return fitsPoorly
}

// selectedFit is for what a dot follows.
func selectedFit(obj gotypes.Object) int {
	switch obj.(type) {
	case *gotypes.PkgName:
		return fitsExactly
	case *gotypes.Var, *gotypes.TypeName:
		return fitsUnknown
	}

	return fitsNot
}
