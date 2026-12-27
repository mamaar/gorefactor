package a

type list []int

const zero = 0

var global = make([]int, 3)

func appends(n int, s []int) {
	a := make([]int, n)
	a = append(a, 1) // want `append to a, which was made with a length`

	var b []int
	b = make([]int, 5)
	_ = append(b, 1) // want `append to b`

	var c = make(list, len(s))
	c = append(c, 1) // want `append to c`

	d, e := make([]int, n), 1
	d = append(d, e) // want `append to d`

	f := make([]int, n)
	f = f[:0]
	f = append(f, 1)

	g := []int{}
	g = make([]int, 1)
	func() { g = append(g, 1) }() // want `append to g`

	global = append(global, 1) // want `append to global`
}

func fine(n int, s []int) {
	a := make([]int, 0, n)
	a = append(a, 1)

	b := make([]int, zero)
	b = append(b, 0x0)

	c := make([]int, 0x0)
	c = append(c, 1)

	d := make([]int, n)
	d[0] = 1
	d = append(d[:0], 1)

	{
		d := []int{}
		d = append(d, 1)
		_ = d
	}

	var t struct{ x []int }
	t.x = make([]int, n)
	t.x = append(t.x, 1)

	// A capacity says the length is meant.
	e := make([]int, 1, n)
	e = append(e, 1)

	m := make(map[int]int, n)
	_, _, _, _, _ = a, b, c, d, m
}
