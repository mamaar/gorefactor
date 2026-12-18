package a

func f(a bool, x int) bool {
	if !(!a && x == 1) { // want `Replace negation with an equivalent expression using fewer negations`
		return true
	}

	return !(a && x == 1)
}
