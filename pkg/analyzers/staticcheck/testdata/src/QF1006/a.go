package a

func f(a, b bool) {
	for {
		if a { // want `could lift into loop condition`
			break
		}

		println()
	}

	for b {
		if a {
			break
		}
	}

	for i := 0; ; i++ {
		if a {
			break
		}

		println(i)
	}

	for {
		if x := 1; x > 0 {
			break
		}
	}

	for {
		if a {
			println()
			break
		}
	}

	for {
		if a {
			break
		} else {
			println()
		}
	}

L:
	for {
		if a {
			break L
		}
	}

	for {
		println()

		if a {
			break
		}
	}
}
