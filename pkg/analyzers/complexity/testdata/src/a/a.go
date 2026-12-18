package a

func branchy(a, b, c, d, e, f, g, h, i, j bool) int { // want `function branchy has cyclomatic complexity 11 \(.*\)`
	n := 0
	if a {
		n++
	}
	if b {
		n++
	}
	if c {
		n++
	}
	if d {
		n++
	}
	if e {
		n++
	}
	if f {
		n++
	}
	if g {
		n++
	}
	if h {
		n++
	}
	if i {
		n++
	}
	if j {
		n++
	}
	return n
}

func simple(a bool) int {
	if a {
		return 1
	}
	return 0
}
