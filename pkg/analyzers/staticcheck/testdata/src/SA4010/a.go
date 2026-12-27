package a

func f(n int, p []int) []int {
	var a []int
	a = append(a, 1) // want `this result of append is never used`

	b := []int{}
	for i := range n {
		b = append(b, i) // want `this result of append is never used`
	}

	c := make([]int, 0, n)
	c = append(c, 1) // want `this result of append is never used`

	d := p[:0]
	d = append(d, 1)

	var e []int
	e = append(e, 1)
	println(len(e))

	var g []int
	g = append(g, 1)
	_ = g

	var h []int
	h = append(p, 1)
	h = append(h, 1)

	var i []int
	i = append(i, 1)

	return i
}

func g() (r []int) {
	r = append(r, 1)

	return
}

var global []int

func h(p []int) {
	global = append(global, 1)
	p = append(p, 1)
}
