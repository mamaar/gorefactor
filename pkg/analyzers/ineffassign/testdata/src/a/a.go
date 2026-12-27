package a

import "unsafe"

import "os"

func use(...any) {}

func get() (int, error) { return 0, nil }

type S struct {
	f int
	a [2]int
}

func (s *S) set() {}

func (s S) read() {}

const zero = 0

func declarations() {
	a, b, c := 0, "", false
	d := 0.0
	e := int(0)
	n := []int(nil)
	a, b, c, d, e, n = 1, "b", true, 1, 1, nil
	use(a, b, c, d, e, n)

	var arr [3]int
	arr = [3]int{1} // want `ineffectual assignment to arr`
	use(len(arr))

	f := zero        // want `ineffectual assignment to f`
	g := S{}         // want `ineffectual assignment to g`
	var h int = 0    // want `ineffectual assignment to h`
	var i *int = nil // want `ineffectual assignment to i`
	f, g, h, i = 1, S{}, 1, new(int)
	use(f, g, h, i)

	var j int
	j = 1
	use(j)
}

func overwritten(c bool) {
	x := 1 // want `ineffectual assignment to x`
	if c {
		x = 2
	} else {
		x = 3
	}
	use(x)
	x = 4 // want `ineffectual assignment to x`

	v, err := get() // want `ineffectual assignment to err`
	use(v)
	v, err = get() // want `ineffectual assignment to v`
	use(err)

	y := 1
	if c {
		y = 2
	}
	use(y)
}

func updates(p int) {
	n := 1
	n++ // want `ineffectual assignment to n`

	m := 1
	use(m)
	m += 2 // want `ineffectual assignment to m`

	p = 1 // want `ineffectual assignment to p`
}

func parameter(p int) {
	p = 1 // want `ineffectual assignment to p`
}

func loops(c []int, n int) {
	sum := 0
	for _, v := range c {
		sum += v
	}
	use(sum)

	for _, v := range c { // want `ineffectual assignment to v`
		v = 1
		use(v)
		v = 2 // want `ineffectual assignment to v`
	}

	var k int
	for k = range n {
	}
	use(k)
	for k = range n { // want `ineffectual assignment to k`
	}

	i := 1
	for ; i < n; i++ {
		break
	}

	for j := 0; j < n; j++ {
		use(j)
		j = 5 // want `ineffectual assignment to j`
		break
	}

	x := 1
	use(x)
	for {
		x = 2 // want `ineffectual assignment to x`
		x = 3 // want `ineffectual assignment to x`
		if n > 0 {
			break
		}
	}
	use(sum)
}

func jumps(c bool) {
	x := 1
again:
	use(x)
	x = 2
	if c {
		goto again
	}

	y := 1
	if c {
		y = 3 // want `ineffectual assignment to y`
		os.Exit(1)
	}
	use(y)

	z := 1
	switch {
	case c:
		z = 2
		fallthrough
	default:
		use(z)
	}

	return

	z = 9
}

func selects(ch chan int) {
	x, ok := <-ch
	use(x, ok)
	select {
	case x, ok = <-ch: // want `ineffectual assignment to ok`
		use(x)
	case x = <-ch: // want `ineffectual assignment to x`
	case ch <- 1:
		x = 3 // want `ineffectual assignment to x`
	}
}

func types(v any) {
	x := 2
	switch y := v.(type) {
	case int:
		x = y
	case string:
		x = 1
	}
	use(x)
}

func closures() {
	x := 1 // want `ineffectual assignment to x`
	x = 2
	f := func() { use(x) }
	f()
	x = 3

	y := 1
	defer func() { use(y) }()
	y = 2

	func() {
		z := 1
		use(z)
		z = 2 // want `ineffectual assignment to z`
		x = 4
	}()
}

func addresses(s S, t S, a [2]int, b [2]int) {
	x := 1
	p := &x
	x = 2
	use(p)

	s = S{}
	s.set()
	s = S{}

	t = S{}
	t.read()
	t = S{} // want `ineffectual assignment to t`

	a = [2]int{}
	use(a[:])
	a = [2]int{}

	b = [2]int{}
	b[0] = 1
	b = [2]int{} // want `ineffectual assignment to b`
}

func fields(s S, p, q *S, c []int) {
	s = S{}
	s.f = 1
	s = S{} // want `ineffectual assignment to s`

	p = q
	p.f = 1
	p = nil // want `ineffectual assignment to p`

	c = []int{1}
	c[0] = 1
	c = nil // want `ineffectual assignment to c`
}

func results() (r int) {
	r = 1 // want `ineffectual assignment to r`
	return 2
}

func bare() (r int) {
	r = 1
	return
}

func deferred() (err error) {
	defer func() { use(err) }()
	_, err = get()
	return nil
}

func recovers() (r int) {
	defer func() { recover() }()
	r = 1
	panic(1)
}

func rescue() { recover() }

func rescued() (r int) {
	defer rescue()
	r = 1
	panic(1)
}

func panics(c bool) (r int) {
	r = 1 // want `ineffectual assignment to r`
	if c {
		panic(1)
	}
	return 2
}

func rescuedByValue() (ok bool) {
	h := func() { _ = recover() }
	defer h()
	ok = true
	panics(true)
	return false
}

type handler interface{ Handle() }

func rescuedUnseen(h handler, make func() func()) (ok bool) {
	defer h.Handle()
	ok = true
	panics(true)
	return false
}

func rescuedByResult(make func() func()) (ok bool) {
	defer make()()
	ok = true
	panics(true)
	return false
}

func harmless() {}

func closes(c bool) (r int) {
	defer harmless()
	r = 1 // want `ineffectual assignment to r`
	if c {
		return 3
	}
	return 2
}

// Without its declaration x is not there to measure.
func measured() (uintptr, int) {
	x := compute()
	var y [3]int = triple()
	z := compute()
	z = 2 // want `ineffectual assignment to z`
	return unsafe.Sizeof(x) + unsafe.Sizeof(z), len(y)
}

func compute() int { return 1 }

func triple() [3]int { return [3]int{} }
