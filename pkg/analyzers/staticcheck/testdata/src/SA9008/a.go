package a

type s struct{}

func f(x any) {
	if x, ok := x.(int); ok {
		println(x)
	} else {
		println(x) // want `x refers to the result of a failed type assertion and is a zero value, not the value that was being type-asserted`
	}

	if x, ok := x.(*s); ok {
	} else {
		println(x) // want `failed type assertion`
	}

	if y, ok := x.(int); ok {
	} else {
		println(y)
	}

	if x, ok := x.(int); !ok {
		println(x)
	}

	if x, ok := x.(string); ok {
	} else {
		x = "a"
		println(x)
	}

	if x, ok := x.(string); ok && x != "" {
	} else {
		println(x)
	}
}
