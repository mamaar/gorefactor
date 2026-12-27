package a

func f(x any, y []any) {
	switch x.(type) { // want `assigning the result of this type assertion to a variable \(switch x := x.\(type\)\) could eliminate type assertions in switch cases`
	case int:
		_ = x.(int)
	}

	switch x.(type) { // want `switch x := x.\(type\)`
	case string:
	case int:
		_, ok := x.(int)
		_ = ok
	}

	switch x.(type) {
	case int:
		_ = x.(string)
	}

	switch x.(type) {
	case int, string:
		_ = x.(int)
	}

	// A clause that asserts another value too is left as it is.
	switch x.(type) {
	case int:
		_ = x.(int) - y[0].(int)
	}

	switch y[0].(type) {
	case int:
		_ = y[0].(int)
	}

	switch x.(type) {
	default:
		_ = x.(int)
	}

	// A clause that assigns x could not do so to a variable of its own type.
	switch x.(type) {
	case int:
		_ = x.(int)
		x = "a"
	}

	switch x := x.(type) {
	case int:
		_ = x
	}
}
