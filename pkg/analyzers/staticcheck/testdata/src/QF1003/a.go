package a

func f(x, z int, l []int) {
	if x == 1 { // want `could use tagged switch on x`
	} else if x == 2 {
		goto end
	}

	if x == 4 || x == 5 { // want `tagged switch on x`
	} else if x == 6 {
		return
	} else {
		println()
	}

	if l[x] == 1 { // want `tagged switch on l\[x\]`
	} else if l[x] == 2 {
	}

	if x == 1 {
	} else if x == len(l) {
	}

	if x == 1 {
	}

	if x == 1 || x == 2 {
	}

	// A chain is judged as a whole.
	if x > 1 {
	} else if x == 2 {
	} else if x == 3 {
	}

	if x == 1 {
	} else if z == 2 {
	}

	if 1 == x {
	} else if 2 == x {
	}

	if len(l) == 1 {
	} else if len(l) == 2 {
	}

	if y := x; y == 12 {
	} else if y == 13 {
	}

	if x == 14 {
	} else if y := x; y == 15 {
	}

	// In a switch, break would leave the switch and not the loop.
	for {
		if x == 7 {
			break
		} else if x == 8 {
		}

		if x == 9 {
		} else if x == 10 {
			continue
		}

		if x == 11 {
			for {
				break
			}
		} else if x == 12 {
		}
	}
end:
}

// A tagged switch cannot name one constant twice.
func twice(x int) {
	if x == 4 {
	} else if x == 4 {
	}
}
