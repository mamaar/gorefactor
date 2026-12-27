package a

import "os"

func f(err error, name string) { // want `argument err is overwritten before first use`
	_, err = os.Open(name)
	println(err)
}

func g(n, m int) int { // want `argument n is overwritten before first use`
	println(m)
	n = 2

	return n
}

var _ = func(x int) int { // want `argument x is overwritten before first use`
	x = 1

	return x
}

func h(n int) int {
	n = n + 1

	return n
}

func i(n int, ok bool) int {
	if ok {
		n = 2
	}

	return n
}

func j(n int) (r int) {
	defer func() { println(n) }()

	n = 2

	return n
}

func k(s []int, p *int) {
	s[0] = 1
	s = nil
	*p = 2
	p = nil
}

func l(n int) int {
	n += 1

	return n
}

func m(n int) { // want `argument n is overwritten before first use`
	n = 1
}

func o(a, b int) int {
	a, b = b, a

	return a + b
}
