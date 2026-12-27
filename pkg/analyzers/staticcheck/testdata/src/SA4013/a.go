package a

func f(b bool) {
	_ = !!b   // want `negating a boolean twice has no effect`
	_ = !(!b) // want `negating a boolean twice has no effect`
	_ = !b
	_ = !(b && !b)
}
