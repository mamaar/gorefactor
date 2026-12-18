package a

func f(x string) { // want `boolean branching on "x" should use a switch statement \(2 branches\)`
	isA := x == "a"
	isB := x == "b"
	if isA {
		doA()
	} else if isB {
		doB()
	}
}

func single(x string) {
	isA := x == "a"
	if isA {
		doA()
	}
}

func doA() {}
func doB() {}
