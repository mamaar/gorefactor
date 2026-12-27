package a

func f(x int, u uint8) {
	_ = x % 1 // want `x % 1 is always zero`
	_ = u % 1 // want `x % 1 is always zero`
	_ = x % 2
	const hits = 1
	_ = x % hits
}
