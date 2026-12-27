package a

import (
	"io"
	"strconv"
)

type s struct{ n int }

var global struct{ n int }

func two() (int, int) { return 1, 2 }

func use(...any) {}

func f(x int, l []int, ch chan int, a any, p *s) (res int, err error) {
	w, v := two() // want `this value of v is never used`
	use(w)
	w, v = two()
	use(w, v)

	n := global.n // want `value of n is never used`
	n = 3
	e := l[0] // want `value of e is never used`
	e = 3
	r := <-ch // want `value of r is never used`
	r = 3
	cv := int64(x) // want `value of cv is never used`
	cv = 3
	cut := l[1:] // want `value of cut is never used`
	cut = nil
	ta, ok := a.(int) // want `value of ta is never used` `value of ok is never used`
	ta, ok = a.(int)
	o := x
	o += 2 // want `value of o is never used`
	o = 1
	inc := l[0]
	inc++ // want `value of inc is never used`
	inc = 1
	neg := -x // want `value of neg is never used`
	neg = 1
	last := x * 2
	use(last)
	last = x * 3                 // want `value of last is never used`
	lit := "a" + strconv.Itoa(1) // want `value of lit is never used`
	lit = "x"
	use(n, e, r, cv, cut, ta, ok, o, inc, neg, lit)

	// Nothing is computed for these, so nothing is thrown away.
	c := 1
	c = 2
	id := x
	id = 3
	cc := int(x)
	cc = 3
	k := two
	k = nil
	st := s{1}
	st = s{}
	ptr := &s{}
	ptr = nil
	nw := new(int)
	nw = nil
	e2 := error(nil)
	e2 = io.EOF
	use(e2)

	bs := []byte(nil)
	bs = []byte{}

	var d int = x + 1
	d = 2
	use(c, id, cc, k, st, ptr, nw, d, p, bs)

	res = x
	res = 1
	err = io.EOF

	return
}
