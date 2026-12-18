package a

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

type point struct{ X, Y int }

type list[T any] struct{ items []T }

func compare(a, b int) {
	_ = a < b  // want `flip-comparison: a < b => a <= b`
	_ = a <= b // want `flip-comparison: a <= b => a < b`
	_ = a > b  // want `flip-comparison: a > b => a >= b`
	_ = a >= b // want `flip-comparison: a >= b => a > b`
	_ = a == b // want `flip-comparison: a == b => a != b`
	_ = a != b // want `flip-comparison: a != b => a == b`
	_ = a<=-b  // want `flip-comparison: a<=-b => a< -b`
}

const limit = 3

func constants() {
	const local = limit + 1
	_ = limit < 4
	_ = [limit + 1]int{}
}

func logical(a, b, c bool) {
	_ = a && b        // want `swap-logical: a && b => a || b`
	_ = a || b        // want `swap-logical: a || b => a && b`
	_ = a && b && c   // want `swap-logical: a && b && c => a && b || c` `swap-logical: a && b => \(a || b\)`
	_ = a || b || c   // want `swap-logical: a || b || c => \(a || b\) && c` `swap-logical: a || b => a && b`
	_ = (a && b) && c // want `swap-logical: \(a && b\) && c => \(a && b\) || c` `swap-logical: a && b => a || b`
}

func conditions(a, b bool, n int) {
	if a { // want `negate-condition: a => !a`
	}

	if !a { // want `negate-condition: !a => a`
	}

	if a && b { // want `negate-condition: a && b => !\(a && b\)` `swap-logical: a && b => a || b`
	}

	// Negating an equality is what flipping it does.
	if n == 0 { // want `flip-comparison: n == 0 => n != 0`
	}

	for n < 3 { // want `flip-comparison: n < 3 => n <= 3` `negate-condition: n < 3 => !\(n < 3\)`
		n++ // want `swap-arithmetic: n\+\+ => n--` `delete-statement: n\+\+ => `
	}

	for i := 0; i < n; i++ { // want `flip-comparison: i < n => i <= n` `negate-condition: i < n => !\(i < n\)`
	}
}

func arithmetic(a, b int, s string) {
	_ = a + b // want `swap-arithmetic: a \+ b => a - b`
	_ = a - b // want `swap-arithmetic: a - b => a \+ b`
	_ = a+-b  // want `swap-arithmetic: a\+-b => a- -b`
	_ = s + s
	a += b // want `swap-arithmetic: a \+= b => a -= b` `delete-statement: a \+= b => `
	a -= b // want `swap-arithmetic: a -= b => a \+= b` `delete-statement: a -= b => `
	s += s // want `delete-statement: s \+= s => `
	_ = a * b
}

func sum[T int | string](a, b T) T {
	return a + b // want `zero-return: return a \+ b => return \*new\(T\)`
}

func check() error {
	err := work()
	if err != nil { // want `flip-comparison: err != nil => err == nil` `drop-error-check: if err != nil \{ return err \} => if err != nil \{\}`
		return err // want `zero-return: return err => return nil`
	}

	if err := work(); err != nil { // want `flip-comparison: err != nil => err == nil` `drop-error-check: if err := work\(\); err != nil \{ println\(\) \} => if err := work\(\); err != nil \{\}`
		println()
	}

	n := 0
	if &n != nil { // want `flip-comparison: &n != nil => &n == nil`
		println() // want `delete-statement: println\(\) => `
	}

	return nil
}

// Without its body the function would lack a return.
func checkAtTheEnd() (int, error) {
	if err := work(); err != nil { // want `flip-comparison: err != nil => err == nil`
		return 0, err // want `zero-return: return 0, err => return 0, nil`
	} else {
		return 1, nil // want `zero-return: return 1, nil => return 0, nil`
	}
}

func work() error { return errors.ErrUnsupported } // want `zero-return: return errors.ErrUnsupported => return nil`

func two() (int, error) { return 0, nil }

func returns(n int) (point, *point, string, time.Duration, [2]bool) {
	if n == 1 { // want `flip-comparison: n == 1 => n != 1`
		return point{}, nil, "", 0, [2]bool{}
	}

	return point{X: 1}, &point{}, "a", time.Second, [2]bool{true} // want `zero-return: .* => return point\{\}, &point\{\}, "a", time.Second, \[2\]bool\{true\}` `zero-return: .* => return point\{X: 1\}, nil, "a", time.Second, \[2\]bool\{true\}` `zero-return: .* => return point\{X: 1\}, &point\{\}, "", time.Second, \[2\]bool\{true\}` `zero-return: .* => return point\{X: 1\}, &point\{\}, "a", 0, \[2\]bool\{true\}` `zero-return: .* => return point\{X: 1\}, &point\{\}, "a", time.Second, \[2\]bool\{\}`
}

func forwarded() (int, error) {
	return two() // want `zero-return: return two\(\) => return 0, nil`
}

func named() (n int) {
	n = 1 // want `delete-statement: n = 1 => `
	return
}

func (l *list[T]) first() (zero T) {
	if len(l.items) == 0 { // want `flip-comparison: len\(l.items\) == 0 => len\(l.items\) != 0`
		return zero // want `zero-return: return zero => return \*new\(T\)`
	}

	return l.items[0] // want `zero-return: return l.items\[0\] => return \*new\(T\)`
}

func statements(c chan int, m map[string]int) int {
	defer close(c) // want `delete-statement: defer close\(c\) => `
	go work()      // want `delete-statement: go work\(\) => `
	c <- 1         // want `delete-statement: c <- 1 => `
	m["a"] = 1     // want `delete-statement: m\["a"\] = 1 => `
	_ = m
	_ = len(m)
	_, _ = two() // want `delete-statement: _, _ = two\(\) => `

	for range 3 {
		continue // want `delete-statement: continue => `
	}

outer:
	for {
		for {
			break outer // want `delete-statement \(unused\): break outer => `
		}
	}

	switch {
	case len(m) > 1: // want `flip-comparison: len\(m\) > 1 => len\(m\) >= 1`
		delete(m, "a") // want `delete-statement: delete\(m, "a"\) => `
	}

	switch len(m) {
	case 1:
		fallthrough
	default:
	}

	panic("end")
}

func onlyUses() {
	n := 1
	os.Getpid() // want `delete-statement \(unused\): os.Getpid\(\) => `
	println(n)  // want `delete-statement \(unused\): println\(n\) => `
	fmt.Println(1) // want `delete-statement: fmt.Println\(1\) => `
	fmt.Println(2) // want `delete-statement: fmt.Println\(2\) => `
}

func closure() func() string {
	return func() string { // want `zero-return: return func\(\) string \{ return fmt.Sprint\("a"\) \} => return nil`
		return fmt.Sprint("a") // want `zero-return: return fmt.Sprint\("a"\) => return ""`
	}
}

func onlyUseInAReturn() string {
	return strings.ToUpper("a") // want `zero-return \(unused\): return strings.ToUpper\("a"\) => return ""`
}

var _ = errors.New("")
