package a

func f(x int) string {
	s := ""
	if x == 1 { // want `if-else chain with 3 branches should be a switch statement`
		s = "one"
	} else if x == 2 {
		s = "two"
	} else {
		s = "many"
	}
	return s
}

func g(x int) string {
	s := "many"
	if x == 1 {
		s = "one"
	}
	return s
}
