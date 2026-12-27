package a

import (
	"strconv"
	"time"
)

var sink int

func pair() (int, error) { return 1, nil }

func compute() int { return 1 }

func two() (int, int) { return 1, 2 }

func trio() (int, int, error) { return 1, 2, nil }

func mapCounter() {
	seen := make(map[string]int) // want `write-only variable seen: delete`
	seen["x"]++
	seen["y"] += 2
	delete(seen, "z")
	println("kept")
}

func trailingComment() {
	n := 0 // want `write-only variable n: delete`
	n++ // counts the calls
	println("kept")
}

func commentsAbove() {
	// belongs to the next statement
	n := 0 // want `write-only variable n: delete`
	// about println
	println("kept")
	n++
}

func appended() {
	var log []string // want `write-only variable log: delete`
	log = append(log, "a", "b")
	log = append(log, "c")
	println("kept")
}

func structFields() {
	var st struct{ a, b int } // want `write-only variable st: delete`
	st.a = 1
	st.b++
	println("kept")
}

func chain() {
	a := 1 // want `write-only variable a: delete`
	b := a // want `write-only variable b: delete`
	b++
	println("kept")
}

func multiple() {
	n, err := strconv.Atoi("1") // want `write-only variable n: delete`
	n++
	println(err)
}

func reused() error {
	var err error
	n := 0 // want `write-only variable n: delete`
	n, err = pair()
	n++
	return err
}

func closures() {
	count := 0 // want `write-only variable count: delete`
	go func() { count++ }()
	defer func() {
		count += 2
	}()
	println("kept")
}

func emptiedIf(c bool) {
	n := 0 // want `write-only variable n: delete`
	if c {
		n++
	}
	println("kept")
}

func emptiedNestedIf(c, d bool) {
	n := 0 // want `write-only variable n: delete`
	if c {
		if d {
			n++
		}
	}
	println("kept")
}

func varForms() {
	var x, y int // want `write-only variable x: delete`
	x++
	y = 3
	sink = y
	var (
		g = 1 // want `write-only variable g: delete`
		h = 2
	)
	g++
	sink = h
}

func varGroup() {
	var (
		g = 1 // want `write-only variable g: delete`
		h = 2 // want `write-only variable h: delete`
	)
	g++
	h++
}

func constantsAndConversions() {
	d := time.Duration(0) // want `write-only variable d: delete`
	d += 5 * time.Second
	println("kept")
}

func shadowed() {
	x := 1
	{
		x := 2 // want `write-only variable x: delete`
		x++
	}
	sink = x
}

func caseBody(i int) {
	switch i {
	case 1:
		n := 0 // want `write-only variable n: delete`
		n++
	default:
		println("kept")
	}
}

func notFixable() {
	a := compute() // want `write-only variable a, not fixable: calls compute`
	a++
	b := 0 // want `write-only variable b, not fixable: divides by a value that may be zero`
	b /= sink
	c := 0 // want `write-only variable c, not fixable: shifts by a value that may be negative`
	c <<= sink
	var arr [3]int
	d := arr[sink] // want `write-only variable d, not fixable: indexes a slice, array or string`
	d++
	e := &sink
	f := *e // want `write-only variable f, not fixable: dereferences a pointer`
	f++
	var i any
	g := i.(int) // want `write-only variable g, not fixable: asserts a type`
	g++
	var j, k any
	m := make(map[any]int) // want `write-only variable m, not fixable: uses a map with interface keys`
	m[1]++
	n := map[any]int{} // want `write-only variable n, not fixable: builds a map of interface keys`
	n[1]++
	s := []int{1, 2}
	o := make(map[int][2]int) // want `write-only variable o, not fixable: converts a slice to an array`
	o[0] = [2]int(s)
	q := make(map[bool]int) // want `write-only variable q, not fixable: compares interface values`
	q[j == k]++
}

func positions() {
	j := 0 // want `write-only variable j, not fixable: it is written in the init or post of a for`
	for i := 0; i < 3; j++ {
		i++
	}
	k := 0 // want `write-only variable k, not fixable: it is written in a labeled statement`
L:
	k++
	if sink > 0 {
		goto L
	}
	l := 0 // want `write-only variable l, not fixable: removing it would leave an empty if body`
	if compute() > 0 {
		l++
	}
	p := 0 // want `write-only variable p, not fixable: removing it would leave an empty if body`
	if sink > 0 {
		p++
	} else {
		println("else")
	}
}

func rangeVar(items []string) {
	seen := make(map[string]int) // want `write-only variable seen, not fixable: removing it would leave it unused`
	for _, it := range items {
		seen[it]++
	}
}

func integerOps(d, u uint, f float64) {
	a := 10 // want `write-only variable a: delete`
	a /= 2
	a <<= u
	b := 1.5 // want `write-only variable b: delete`
	b /= f
	c := 1 // want `write-only variable c: delete`
	c = c % 3
	e := 8 // want `write-only variable e, not fixable: shifts by a value that may be negative`
	e = e >> int(d)
}

func generics[T ~int | ~float64](x, y T) {
	var q T // want `write-only variable q: delete`
	q++
	var r []T // want `write-only variable r: delete`
	r = append(r, x)
	var s T // want `write-only variable s: delete`
	s += x * y
	var z T // want `write-only variable z, not fixable: divides by a value that may be zero`
	z = x / y
	z++
}

func suppressed() {
	n := 0 //nolint:writeonly // kept
	n++
	m := 0
	m++ //nolint
}

func goroutines() {
	n := 0 // want `write-only variable n: delete`
	done := make(chan bool)
	go func() {
		n++
		done <- true
	}()
	<-done
}

func outerReadOnlyByDeletedStatement() {
	x := 1 // want `write-only variable x: delete`
	{
		x := x + 1 // want `write-only variable x: delete`
		x++
	}
}

func blockComments() {
	n := 0 // want `write-only variable n: delete`
	n++ /* counted */
	n++ // one
	// two
	println("kept")
}

func newVarsStay() int {
	a, b := two() // want `write-only variable b: delete`
	b++
	return a
}

func mixedRedeclare() int {
	a, err := pair()
	b, c, err := trio() // want `write-only variable b: delete`
	b++
	_ = err
	return a + c
}

func storesPointers(p *Object, objs []*Object, c closer, err error) {
	var held []*Object // want `write-only variable held: delete`
	held = append(held, p)
	var byName = map[string]*Object{} // want `write-only variable byName: delete`
	byName["a"] = p
	var files []closer // want `write-only variable files: delete`
	files = append(files, c)
	var all []*Object // want `write-only variable all: delete`
	all = append(all, objs...)
	var funcs []func() // want `write-only variable funcs: delete`
	funcs = append(funcs, func() { println(p) })
	var holder struct{ o *Object } // want `write-only variable holder: delete`
	holder.o = p
	var keyed = map[*Object]bool{} // want `write-only variable keyed: delete`
	keyed[p] = true
	var errs []error // want `write-only variable errs: delete`
	errs = append(errs, err)
}

func buildsFresh(n int) {
	var fresh []*Object // want `write-only variable fresh: delete`
	fresh = append(fresh, &Object{n: n}, nil)
	var funcs []func() // want `write-only variable funcs: delete`
	funcs = append(funcs, func() { println(n) })
	var grid [][]int // want `write-only variable grid: delete`
	grid = append(grid, []int{n}, make([]int, 2))
	var names = map[string]*Object{} // want `write-only variable names: delete`
	names["a"] = &Object{}
}

type Object struct{ n int }

type closer interface{ Close() error }

func moreForms(ch chan int, n int) int {
	r := <-ch // want `write-only variable r, not fixable: receives from a channel`
	r++
	mk := make([]int, n) // want `write-only variable mk, not fixable: makes a value of a size that may panic`
	mk = append(mk, 1)
	x, y := 1, 2 // want `write-only variable x: delete` `write-only variable y: delete`
	x, y = y, x
	var a int
	a, b := two() // want `write-only variable b: delete`
	b++
	k := 0 // want `write-only variable k, not fixable: it is written in the init of an if`
	if k = compute(); sink > 0 {
		sink++
	}
	k++
	m := 0 // want `write-only variable m, not fixable: it is written in the init of a switch`
	switch m = 1; sink {
	}
	m++
	return a
}

var pkgBuf []byte

func sharedParameter(args []string) {
	args = append(args, "x")
	m := map[string][]string{} // want `write-only variable m, not fixable: appends to a slice that may share its array`
	m["all"] = append(args, "y")
}

func sharedPackageVar() {
	pkgBuf = append(pkgBuf, 'a')
	n := len(append(pkgBuf, 'b')) // want `write-only variable n, not fixable: appends to a slice that may share its array`
	n++
}

func sharedAlias() {
	base := make([]int, 1, 8)
	all := base[:3]
	println(len(all))
	n := len(append(base, 7)) // want `write-only variable n, not fixable: appends to a slice that may share its array`
	n++
}

func sumInLoop(rows []int) {
	total := 0 // want `write-only variable total: delete`
	for _, v := range rows {
		sum := 0 // want `write-only variable sum, not fixable: removing it would leave v unused`
		sum += v
		total += sum
	}
}

func counterInLoop(rows []int) {
	for _, v := range rows {
		n := 0 // want `write-only variable n, not fixable: removing it would leave v unused`
		n += v
	}
}

func sizedByLen(items []string, n int) {
	seen := make(map[string]bool, len(items)) // want `write-only variable seen: delete`
	seen["a"] = true
	buf := make([]int, 0, len(items)) // want `write-only variable buf: delete`
	buf = append(buf, 1)
	big := make([]int, 0, n) // want `write-only variable big, not fixable: makes a value of a size that may panic`
	big = append(big, 1)
}

func sizedTogether(a, b []int) {
	l := make([]int, len(a), 2) // want `write-only variable l, not fixable: makes a value of a size that may panic`
	l = append(l, 1)
	c := make([]int, 3, len(a)) // want `write-only variable c, not fixable: makes a value of a size that may panic`
	c = append(c, 1)
	lc := make([]int, len(a), len(b)) // want `write-only variable lc, not fixable: makes a value of a size that may panic`
	lc = append(lc, 1)
	one := make([]int, len(a)) // want `write-only variable one: delete`
	one = append(one, 1)
	capped := make([]int, 0, cap(b)) // want `write-only variable capped: delete`
	capped = append(capped, 1)
	huge := make([][1 << 30]byte, len(a)) // want `write-only variable huge, not fixable: makes a value of a size that may panic`
	huge = append(huge, [1 << 30]byte{})
}

func grouped(k string, v int) {
	groups := map[string][]int{} // want `write-only variable groups: delete`
	groups[k] = append(groups[k], v)
}

func declaredInInit() {
	for i, n := 0, 0; i < 3; i++ { // want `write-only variable n, not fixable: it is written in the init or post of a for`
		n++
	}
	if x := 0; sink > 0 { // want `write-only variable x, not fixable: it is written in the init of an if`
		x++
	}
}

func dropsPairs(n int) int {
	var x []int // want `write-only variable x: delete`
	var y int
	x = append(x, 1)
	x, y = nil, n
	var u uint64 // want `write-only variable u: delete`
	var s string
	u++
	u, s = 1<<63, "a"
	return y + len(s)
}

func stmtSharesLine() func(uint64) bool {
	var sum uint64 // want `write-only variable sum: delete`
	return func(n uint64) bool { sum += n; return true }
}

func conditionGoes(a, b int) {
	limit := a // want `write-only variable limit: delete`
	hits := 0  // want `write-only variable hits: delete`
	if limit > 3 {
		hits++
	}
}

func rangeAssignUse(s []int) {
	y := 0
	for y = range s {
	}
	x := 0 // want `write-only variable x, not fixable: removing it would leave y unused`
	x += y
}

func parenAssignUse() {
	y := compute()
	(y) = 2
	x := 0 // want `write-only variable x, not fixable: removing it would leave y unused`
	x += y
}

func droppedPairUse(n int) int {
	var arr [3]int
	x, y := len(arr), n // want `write-only variable x, not fixable: removing it would leave arr unused`
	x++
	return y
}

func sameLine(n int) {
	x := n // want `write-only variable x: delete`
	x = 1; x++
}

type generic[K comparable, V any] struct {
	key   K
	value V
}

// The elements have no size until the function is instantiated.
func sizedByTypeParameter[K comparable, V any](m map[K]V) {
	entries := make([]generic[K, V], 0, len(m)) // want `write-only variable entries, not fixable: makes a value of a size that may panic`
	for k, v := range m {
		entries = append(entries, generic[K, V]{k, v})
	}
}
