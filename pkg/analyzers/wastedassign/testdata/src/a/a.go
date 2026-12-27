package a

func use(...any) {}

func stores(c bool, p int) {
	a := 0  // want `assigned to a, but reassigned without using the value`
	b := "" // want `assigned to b, but reassigned without using the value`
	a, b = 1, "b"
	use(a, b)
	a = 2 // want `assigned to a, but never used afterwards`

	p = 1 // want `assigned to p, but never used afterwards`

	x := 1
	use(x)
	x = 2 // want `assigned to x, but reassigned without using the value`
	if c {
		x = 3 // want `assigned to x, but never used afterwards`
	}
}

func results() (r int) {
	r = 1 // want `assigned to r, but reassigned without using the value`
	return 2
}
