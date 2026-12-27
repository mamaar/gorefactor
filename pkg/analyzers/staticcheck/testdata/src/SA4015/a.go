package a

import "math"

type n int

func f(i int, u uint8, x n, y float64) {
	_ = math.Ceil(float64(i))     // want `calling math.Ceil on a converted integer is pointless`
	_ = math.Floor(float64(u))    // want `calling math.Floor on a converted integer is pointless`
	_ = math.Trunc(float64(x))    // want `calling math.Trunc on a converted integer is pointless`
	_ = math.IsNaN(float64(i))    // want `calling math.IsNaN on a converted integer is pointless`
	_ = math.IsInf(float64(i), 0) // want `calling math.IsInf on a converted integer is pointless`
	_ = math.Ceil(float64(i) / 2)
	_ = math.Ceil(y)
	_ = math.Ceil(float64(y))
	_ = math.Sqrt(float64(i))
}
