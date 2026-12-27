package a

func f(x bool, l []int, m map[int]int, ch chan int, seq func(func(int) bool)) int {
	// And of an iterator's.
	for v := range seq {
		if x {
			println()
		}

		return v
	}
	for x {
		if x {
			return 1
		}

		break // want `the surrounding loop is unconditionally terminated`
	}

	for _, v := range l {
		if x {
			println()
		}

		return v // want `unconditionally terminated`
	}

outer:
	for x {
		switch {
		default:
			break
		}

		break outer // want `unconditionally terminated`
	}

	// One element of a map is taken this way.
	for k := range m {
		if x {
			println()
		}

		return k
	}

	for x {
		break
	}

	for _, v := range l {
		return v
	}

	for x {
		if x {
			continue
		}

		break
	}

	for x {
		for {
			continue
		}

		return 1
	}

	for x {
		select {
		case <-ch:
			return 1
		}
	}

	return 0
}

type table interface{ ~map[int]int }

func ofTypeParameters[M ~map[int]int, N table, S ~func(func(int) bool), L ~[]int](m M, n N, s S, l L, x bool) int {
	for k := range m {
		if x {
			println()
		}

		return k
	}

	for k := range n {
		if x {
			println()
		}

		return k
	}

	for k := range s {
		if x {
			println()
		}

		return k
	}

	for _, v := range l {
		if x {
			println()
		}

		return v // want `unconditionally terminated`
	}

	return 0
}
