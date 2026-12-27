package a

func f(x, y bool) {
	if x { // want `empty branch`
	}

	if x { // want `empty branch`
	} else { // want `empty branch`
	}

	if x {
		println()
	} else { // want `empty branch`
	}

	if x {
	} else {
		println()
	}

	if x {
		println()
	} else if y { // want `empty branch`
	}

	if x { // want `empty branch`
		// nothing yet
	}

	if x {
		{
		}
	}

	for x {
	}

	_ = func() {
		if x { // want `empty branch`
		}
	}
}

var _ = func(x bool) {
	if x {
	}
}
