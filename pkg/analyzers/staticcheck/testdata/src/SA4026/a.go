package a

func f(x float64) {
	_ = -0.0         // want `cannot express negative zero`
	_ = float32(-0.) // want `cannot express negative zero`
	var y float64 = -0
	_ = -float64(0) // want `cannot express negative zero`
	_ = -0
	_ = -0e0 + 0e0
	_ = []float64{+0, -0}
	_ = -0.000
	_ = -x
	_ = -1.0
	_ = y
}
