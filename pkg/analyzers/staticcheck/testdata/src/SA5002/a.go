package a

func f(c bool) {
	for { // want `this loop will spin`
	}
}

func g() {
	for false {
	} // nothing

	for {
		println()
	}
}

func h(c *bool) {
	for *c {
	}
}
