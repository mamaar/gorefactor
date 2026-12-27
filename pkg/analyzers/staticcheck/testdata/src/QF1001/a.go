package a

func f(a, b bool, x, y int, g, h float64, m map[int]float64, i any, v *int) {
	_ = !(isNaN(g) && isNaN(h)) // want `De Morgan`
	_ = !(a && b)               // want `could apply De Morgan's law`
	_ = !(x == y)               // want `De Morgan`
	_ = !(x < y)                // want `De Morgan`
	_ = !(a && b)               // want `De Morgan`
	_ = !!(a && b)              // want `De Morgan`
	_ = !(a && !(b || a))       // want `De Morgan` `De Morgan`
	_ = !(v == nil && !a)       // want `De Morgan`
	_ = !a
	_ = !(a)
	_ = !(!a)
	// Negating a comparison of floats changes what NaN gives.
	_ = !(g < h)
	_ = !(g > 0 && a)
	_ = !(int(g) > 0 && a)
	_ = !(a && m[0] > 1)
	_ = !(i == 1.5)
}

func isNaN(f float64) bool { return f != f }
