package a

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
	for i := 0; i < length(); i++ { // want `range over an integer`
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
