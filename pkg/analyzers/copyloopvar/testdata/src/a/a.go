package a

func use(...int) {}

func ranged(xs []int) {
	for i, v := range xs {
		i := i // want `copy of loop variable i`
		v := v // want `copy of loop variable v`
		x := v
		y, z := i, v
		var w = v
		use(i, v, x, y, z, w)
	}

	for _, v := range xs {
		n, v := 1, v // want `copy of loop variable v`
		use(n, v)
	}
}

func counted() {
	for i, j := 0, 0; i < 3; i, j = i+1, j+1 {
		j := j // want `copy of loop variable j`

		if j > 0 {
			i := i
			use(i)
		}

		func() {
			i := i
			use(i)
		}()

		use(i, j)
	}
}

// Variables declared outside the loop are shared by its iterations.
func assigned(xs []int) {
	var k, v int

	for k, v = range xs {
		k := k
		use(k, v)
	}

	for k = 0; k < 3; k++ {
		k := k
		use(k)
	}
}
