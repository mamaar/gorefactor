package a

const half = 1 / 2 // want `the integer division '1 / 2' results in zero`

func f(x int) {
	_ = 2 / 3             // want `the integer division '2 / 3' results in zero`
	var y float64 = 5 / 9 // want `results in zero`
	_ = 3 / 2
	_ = 0 / 3
	_ = 2. / 3
	_ = x / 100
	_ = y
}
