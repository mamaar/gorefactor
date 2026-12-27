package a

import (
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"unsafe"
)

func assigns(x, y int, a []int, s string, p *int, f float64, ok bool) {
	x = x + 2                 // want `assignOp: replace .x = x \+ 2. with .x \+= 2.`
	x = x - 1                 // want `assignOp: replace .x = x - 1. with .x--.`
	a[y] = a[y] + 1           // want `assignOp: replace .a\[y\] = a\[y\] \+ 1. with .a\[y\]\+\+.`
	*p = *p &^ 2              // want `assignOp`
	s = s + "a"               // want `assignOp`
	f = f + 1.0               // want `assignOp: replace .f = f \+ 1.0. with .f \+= 1.0.`
	for ; x < 10; x = x * 2 { // want `assignOp`
	}
	x = 2 + x
	x = y * x
	s = "a" + s
	ok = ok && true
	a[cap(a)] = a[cap(a)] + 2
	x = x + y + 1
	x, y = x+2, y
}

func conditions(x, y int, s string) {
	const low, high = 1, 5
	_ = x < low && x > high // want `badCond: .x < low && x > high. condition is always false`
	_ = x+y < 1 && x+y > 5  // want `badCond`
	_ = x == 1 && x == 2    // want `badCond: .x == 1 && x == 2. condition is suspicious`
	_ = x == y && x == 2    // want `badCond`
	name := func() string { return s }
	_ = s == "a" && s == name()
	for i := 0; i > x; i++ { // want `badCond: .i > x. in loop; probably meant .i < x.\?`
		break
	}
	for i := 0; x < i; i++ { // want `badCond: .x < i. in loop; probably meant .x > i.\?`
	}

	_ = x > 10 && x < 5
	_ = x < 1 && x > 1
	_ = x < 1 || x > 5
	_ = x != 1 || x != 2
	_ = y > 0 && x == 1 && x == 2
	for i := x; i > y; i++ {
		break
	}
	for i := 10; i < 0; i++ {
	}
}

type row struct{ s string }

func subExprs(x int, f float64, a []row, c chan int, s string) {
	_ = x - x                                                     // want `dupSubExpr: suspicious identical LHS and RHS for .-. operator`
	_ = x == x                                                    // want `dupSubExpr`
	_ = int64(x) - int64(x)                                       // want `dupSubExpr`
	_ = x > 0 || x > 0                                            // want `dupSubExpr`
	sort.Slice(a, func(i, j int) bool { return a[i].s < a[i].s }) // want `dupSubExpr`

	_ = x + x
	_ = x * x
	_ = x << x
	_ = f != f
	_ = f - f
	_ = len(s) - len(s)
	_ = <-c - <-c
	_ = unsafe.Sizeof(x) - unsafe.Sizeof(x)
	_ = []int{1}[0] == []int{2}[0]
	_ = slices.Max([]int{x}) == slices.Max([]int{x})
}

func derefs() {
	type count int
	_ = *new(bool)           // want `newDeref: replace .\*new\(bool\). with .false.`
	_ = *new(float64)        // want `newDeref: replace .\*new\(float64\). with .0.0.`
	_ = *new(string)         // want `newDeref: replace .\*new\(string\). with .""`
	_ = *new(count)          // want `newDeref: replace .\*new\(count\). with .count\(0\).`
	_ = *new([]int)          // want `newDeref: replace .\*new\(\[\]int\). with .\[\]int\(nil\).`
	_ = *new(*int)           // want `newDeref: replace .\*new\(\*int\). with .\(\*int\)\(nil\).`
	_ = *new(row)            // want `newDeref: replace .\*new\(row\). with .row\{\}.`
	_ = *new(complex64)      // want `newDeref: replace .\*new\(complex64\). with .complex64\(0\).`
	_ = *new(unsafe.Pointer) // want `newDeref: replace .\*new\(unsafe.Pointer\). with .unsafe.Pointer\(nil\).`
	_ = *new(chan int)
	_ = *new(func())
}

func genericDeref[G any]() { _ = *new(G) }

func lengths(s []int, str string, c chan int) {
	_ = len(s) >= 0   // want `sloppyLen: len\(s\) >= 0 is always true`
	_ = len(c) < 0    // want `sloppyLen: len\(c\) < 0 is always false`
	_ = len(str) <= 0 // want `sloppyLen: len\(str\) <= 0 can be len\(str\) == 0`
	_ = 0 <= len(s)
	_ = cap(s) >= 0
	_ = len(s) > -1
}

func asserts(r io.Reader, x any, e error, t fmt.Stringer) {
	_ = r.(io.Reader)    // want `sloppyTypeAssert: type assertion from/to types are identical`
	_ = x.(any)          // want `sloppyTypeAssert`
	_ = t.(fmt.Stringer) // want `sloppyTypeAssert`
	_ = r.(any)
	_ = e.(interface{ Error() string })
	_, _ = x.(any)
}

type point struct{ x int }

func (point) value()    {}
func (*point) pointer() {}

type handle *point

type ip []byte

func (ip) equal() {}

type table [4]int

func pointees(i *ip, t *table, h handle, deep **ip) {
	(*i).equal()     // want `underef: could simplify \(\*i\).equal to i.equal`
	_ = (*t)[0]      // want `underef`
	(**deep).equal() // want `underef: could simplify \(\*\*deep\).equal to \(\*deep\).equal`
}

func underefs(k *point, a *[3]int, deep **point, ps *[]int, h handle, fs *struct{ f func() }) {
	_ = (*k).x     // want `underef: could simplify \(\*k\).x to k.x`
	(*k).value()   // want `underef: could simplify \(\*k\).value to k.value`
	_ = (*a)[0]    // want `underef: could simplify \(\*a\)\[0\] to a\[0\]`
	_ = (**deep).x // want `underef: could simplify \(\*\*deep\).x to \(\*deep\).x`
	_ = (*h).x     // want `underef`
	(*fs).f()      // want `underef`
	(*k).pointer()
	_ = (*ps)[0]
	_ = (*a)[0:1]
	_ = (*deep).x
}

type named []byte

type service struct{}

func (service) do(int) int      { return 0 }
func (*service) change(int) int { return 0 }

func double(x int) int           { return 2 * x }
func sum(x ...int) int           { return 0 }
func join[A, B any](A, B) string { return "" }

func lambdas(s service, ps *service, w io.Writer) {
	// The method value would copy moved as it is now.
	moved := s
	_ = func(x int) int { return moved.do(x) }
	moved = service{}

	var kept service
	_ = func(x int) int { return kept.change(x) } // want `unlambda: replace .* with .kept.change.`
	kept = service{}

	var local = double
	_ = func(x int) int { return double(x) }                     // want `unlambda: replace .func\(x int\) int \{ return double\(x\) \}. with .double.`
	_ = func(x int) int { return s.do(x) }                       // want `unlambda: replace .* with .s.do.`
	_ = func(a, b string) bool { return strings.Contains(a, b) } // want `unlambda: replace .* with .strings.Contains.`
	_ = func(x ...int) int { return sum(x...) }                  // want `unlambda`

	_ = func(x int) int { return local(x) }
	_ = func(x int) int { return ps.change(x) }
	_ = func(x int) any { return double(x) }
	_ = func(p []byte) (int, error) { return w.Write(p) }
	_ = func(x int) int { return int(x) }
	_ = func(x []int) int { return len(x) }
	_ = func(x int) { double(x) }
	_ = func(x int) int { return sum(x) }
	_ = func(x ...any) string { return fmt.Sprint(x) }
	_ = func(x, y int) int { return double(x) }
	_ = func(a, b string) bool { return strings.Contains(b, a) }
	_ = func(a string, b int) string { return join(a, b) }
}

func slicing(s []int, str string, arr [3]int, pa *[3]int, ps *[]int, n named) {
	_ = s[:]     // want `unslice: could simplify s\[:\] to s`
	_ = str[:]   // want `unslice`
	_ = (*ps)[:] // want `unslice: could simplify \(\*ps\)\[:\] to \(\*ps\)`
	_ = arr[:]
	_ = pa[:]
	_ = s[0:]
	_ = n[:]
}

func selfComparisons[F ~float64 | ~int, I ~int, A any, C comparable](f F, i I, c C) {
	_ = f != f
	_ = c == c
	_ = i != i // want `dupSubExpr`
}
