package a

type s struct{ a, b int }

func f(x, z int, l []int, w s) {
	switch { // want `could use tagged switch on x`
	case x == 1 || x == 2:
	case (x == 3):
		break
	}

	switch y := x; { // want `tagged switch on y`
	case y == l[0]:
	default:
	}

	switch { // want `tagged switch on w.a`
	case w.a == 1:
	}

	switch {
	case x == 1 || z == 2:
	}

	switch {
	case x == 1:
	case x > 3:
	}

	switch {
	case 1 == x:
	}

	switch {
	case w.a == 1:
	case w.b == 2:
	}

	switch {
	case len(l) == 1:
	}

	switch {
	default:
	}

	switch x {
	case 1:
	}
}

// A tagged switch cannot name one constant twice.
func twice(x int) {
	const one = 1

	switch {
	case x == 1:
	case x == one:
	}

	switch {
	case x == 2 || x == 3:
	case x == 3:
	}
}
