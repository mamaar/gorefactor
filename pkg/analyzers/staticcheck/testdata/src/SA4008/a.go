package a

func f(n, j int, s []int) {
	for i := 0; i < 10; j++ { // want `variable in the loop condition never changes`
	}

	for i := 0; i < len(s); j++ { // want `variable in the loop condition never changes`
		println(i)
	}

	for i := 0; i < n; j++ {
		n--
	}

	for i := 0; i < 10; j++ {
		i += 2
	}

	for i := 0; i < j; j-- {
	}

	for i := 0; i < 10; j++ {
		func() { i++ }()
	}

	for i := 0; i < 10; i++ {
	}

	for i, k := 0, 0; k < 10; k++ {
		println(i)
	}

	for ; j < 10; n++ {
	}
}
