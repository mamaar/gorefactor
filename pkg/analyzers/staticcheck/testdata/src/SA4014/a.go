package a

func g() bool { return true }

func f(a, b int, c chan bool) {
	if a > 0 {
	} else if a > 0 { // want `this condition occurs multiple times in this if/else if chain`
	}

	if a == 1 {
	} else if b == 1 {
	} else if a == 1 { // want `this condition occurs multiple times`
	}

	if a == 1 {
	} else if a == 2 {
	}

	if g() {
	} else if g() {
	}

	if <-c {
	} else if <-c {
	}

	if x := a; x > 0 {
	} else if x := b; x > 0 {
	}

	if a > 0 {
	} else {
		if a > 0 {
		}
	}

	if a > 0 {
	} else if b = a; a > 0 {
	}
}
