package a

import "testing"

type state struct {
	n     int
	items []int
}

type count int

const limit = 10

const first = 0

func use(...any) {}

func loops(n int, s []int, st state, p *int, m map[int]int, c count, length func() int) {
	for i := 0; i < 10; i++ { // want `range over an integer`
		use(i)
	}
	for i := 0; n > i; i += 1 { // want `range over an integer`
		use(i)
	}
	for i := 0x0; i < limit; i = i + 1 { // want `range over an integer`
	}
	for i := int(0); i < len(s); i = 1 + i { // want `range over an integer`
		s[i] = 0
	}
	for i := count(0); i < c; i++ { // want `range over an integer`
		use(i)
	}
	for i := 0; i < length(); i++ {
	}
	for i := 0; i < st.n+*p; i++ { // want `range over an integer`
		st.items = nil
	}

	for i := 0; i <= 9; i++ { // want `range over an integer`
	}
	for i := 0; i <= limit; i++ { // want `range over an integer`
	}
	for r := rune(0); r < 10; r++ { // want `range over an integer`
	}
	for i := first; i < 10; i++ {
	}

	var j int
	for j = 0; j < n; j++ { // want `range over an integer`
		use(j)
	}

	for i := 1; i < n; i++ {
	}
	for i := 0; i <= n; i++ {
	}
	for i := 0; i != n; i++ {
	}
	for i := 0; i < n && n > 0; i++ {
	}
	for i := 0; i < n; i += 2 {
	}
	for i, k := 0, 1; i < n; i++ {
		use(k)
	}
	for i := 0; i < n; {
		i++
	}
}

// The loop or the bound changes under way.
func changing(n int, s []int, st state, m map[int]int) {
	for i := 0; i < n; i++ {
		n--
	}
	for i := 0; i < n; i++ {
		i++
	}
	for i := 0; i < n; i++ {
		func() { n++ }()
	}
	for i := 0; i < n; i++ {
		n, _ = 1, 2
	}
	for i := 0; i < n; i++ {
		for n = range s {
		}
	}
	for i := 0; i < len(s); i++ {
		s = append(s, i)
	}
	for i := 0; i < st.n; i++ {
		st.n++
	}
	for i := 0; i < st.n; i++ {
		st = state{}
	}
	for i := 0; i < s[0]; i++ {
		s[0]--
	}
	for i := 0; i < len(m); i++ {
		m[i] = 1
	}
	for i := 0; i < n; i++ {
		grow(&i)
	}
	for i := 0; i < n; i++ {
		grow(&n)
	}
}

func grow(p *int) { *p++ }

// range needs one underlying type, and the count n+1 must fit it.
func types_[T int | int8, U ~int](t T, u U, f float64) {
	for i := T(0); i < t; i++ {
	}
	for i := U(0); i < u; i++ {
	}
	for i := float64(0); i < f; i++ {
	}
	for i := byte(0); i <= 254; i++ { // want `range over an integer`
	}
	for i := byte(0); i <= 255; i++ {
	}
	for i := int8(0); i <= 127; i++ {
	}
}

func lengths(s []int, ar [3]int, str string, st state, m map[int]int) {
	for i := range len(s) { // want `range over s`
		use(i)
	}
	for range len(ar) { // want `range over ar`
	}

	for i := range len(str) {
		use(i)
	}
	for i := range len(st.items) {
		use(i)
	}
	for i := range len(m) {
		use(i)
	}
}

var global int

// range would leave the last value in j, not the bound.
func leftOver(n int, c bool) (result int) {
	var a, b, d, e, f int
	for a = 0; a < n; a++ {
	}
	use(a)

	for c {
		use(b)
		for b = 0; b < n; b++ {
		}
	}

	p := &d
	for d = 0; d < n; d++ {
	}
	use(p)

	read := func() { use(e) }
	for e = 0; e < n; e++ {
		read()
	}

	for f = 0; f < n; f++ {
		defer func() { use(f) }()
	}

	for global = 0; global < n; global++ {
	}

	for result = 0; result < n; result++ {
	}

	return
}

func overwritten(n int) {
	var j int

	for j = 0; j < n; j++ { // want `range over an integer`
		use(j)
	}
	j = 1
	for j = 0; j < n; j++ { // want `range over an integer`
		use(j)
	}
	for j = 1; j < n; j++ {
		use(j)
	}
}

type queue struct {
	n     int
	items []int
	byKey map[int]int
}

func (q *queue) Len() int { return len(q.items) }

func (q *queue) Push(v int) { q.items = append(q.items, v); q.n++ }

var width int

// The body may change what the bound reads where no assignment shows it.
func elsewhere(q *queue, v queue, m map[int]int, ch chan int, n int, s []int) {
	for i := 0; i < q.Len(); i++ {
		q.Push(i)
	}
	for i := 0; i < len(q.items); i++ {
		q.Push(i)
	}
	for i := 0; i < q.n; i++ {
		q.Push(i)
	}
	for i := 0; i < v.n; i++ {
		v.Push(i)
	}
	p := &n
	for i := 0; i < n; i++ {
		*p = 0
	}
	for i := 0; i < len(m); i++ {
		grow(&i)
	}
	for i := 0; i < len(m); i++ {
		delete(m, i)
	}
	for i := 0; i < len(ch); i++ {
	}
	for i := 0; i < <-ch; i++ {
	}
	for i := 0; i < q.n; i++ {
		use(<-ch)
	}
	for i := 0; i < width; i++ {
		use(i)
	}

	k := 3
	shrink := func() { k-- }
	for i := 0; i < k; i++ {
		shrink()
	}

	other := q
	for i := 0; i < q.n; i++ {
		other.n = 0
	}

	l := 3
	func() {
		for i := 0; i < l; i++ {
			shrink()
		}
	}()
}

// Here nothing in the body can.
func steady(q *queue, v queue, m map[int]int, n int, s []int) {
	for i := 0; i < q.n; i++ { // want `range over an integer`
		x := i
		x++
	}
	for i := 0; i < len(m); i++ { // want `range over an integer`
		_ = len(s) + i
	}
	for i := 0; i < v.n; i++ { // want `range over an integer`
		use(i)
	}
	for i := 0; i < len(s)-int(int8(n)); i++ { // want `range over an integer`
		use(i)
	}
	for i := 0; i < width; i++ { // want `range over an integer`
	}
}

// Slicing what is no array takes no address, and only the testing package sets N.
func unchanged(b *testing.B, s []int, str string) {
	for i := 0; i < len(s); i++ { // want `range over an integer`
		use(s[:i])
	}
	for i := 0; i < len(str); i++ { // want `range over an integer`
		use(str[i:])
	}
	for i := 0; i < b.N; i++ { // want `range over an integer`
		use(i)
	}

	var ar [3]int
	view := ar[:]
	for i := 0; i < ar[0]; i++ {
		use(view)
	}
}
