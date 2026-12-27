package a

type node struct{ next *node }

func f(n int) {
	f(n - 1) // want `infinite recursive call`
}

func g(n int) int {
	n++

	return g(n) + 1 // want `infinite recursive call`
}

func (x *node) walk() {
	x.walk() // want `infinite recursive call`
}

func (x *node) follow() {
	x.next.follow()
}

func h(n int) {
	if n == 0 {
		return
	}

	h(n - 1)
}

func i(n int) {
	go i(n)
}

func j() {
	defer func() { j() }()
}

func k(b bool) bool {
	return b && k(b)
}

func l(n int) {
	check(n)
	l(n - 1)
}

func m(n int) int {
	switch {
	case n == 0:
		return 0
	}

	return m(n - 1)
}

func check(n int) {
	if n == 0 {
		panic("done")
	}
}

func o(x *node) {
	_ = x.next.next
	o(x.next)
}
