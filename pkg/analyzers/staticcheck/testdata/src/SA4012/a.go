package a

import "math"

func f(x float64) {
	_ = x == math.NaN() // want `no value is equal to NaN`
	_ = math.NaN() != x // want `no value is equal to NaN`
	_ = x < math.NaN()  // want `no value is equal to NaN`
	_ = math.IsNaN(x)
	_ = x == math.Inf(1)
}
