package a

// An example shows where a caller's code would go.
func Example() {
	var x bool
	if x {
		// Handle it.
	}
}

func helper(x bool) {
	if x { // want `empty branch`
	}
}
