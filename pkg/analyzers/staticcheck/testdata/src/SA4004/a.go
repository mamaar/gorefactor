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
