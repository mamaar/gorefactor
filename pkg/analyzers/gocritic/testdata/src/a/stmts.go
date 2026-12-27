package a

import (
	"fmt"
	"os"
	"strings"
)

type iface interface{ M() }
type wider interface {
	iface
	N()
}
type impl struct{}

func (impl) M() {}

func caseOrders(v any) {
	switch v.(type) {
	case iface:
	case wider: // want `caseOrder: case wider must go before the iface case`
	case nil, *impl: // want `caseOrder: case \*impl must go before the iface case`
	}
	switch v.(type) {
	case any:
	case int: // want `caseOrder: case int must go before the any case`
	}
	switch v.(type) {
	case wider:
	case iface:
	case string:
	}
}

func defaults(x int, c chan int) {
	switch x {
	case 1:
	default: // want `defaultCaseOrder`
	case 2:
	}
	switch x {
	default:
	case 1, 2:
	}
	select {
	case <-c:
	default:
	case c <- 1:
	}
}

func Capitals(IN int, _ int) (ERR error) { // want "captLocal: `IN' should not be capitalized" "captLocal: `ERR' should not be capitalized"
	X := 1
	_ = func(P int) {}
	_ = X
	return nil
}

func (R *impl) Recv() {} // want "captLocal: `R'"

func generic[T any](V T) {} // want "captLocal: `V'"

func branches(c bool, x int) int {
	if c { // want `dupBranchBody: both branches in if statement have same body`
		return x
	} else {
		return x
	}
}

func cases(x int, c chan int, next func() int) {
	switch x {
	case 1, next(), next(): // want `dupCase: 'case next\(\)' is duplicated`
	}
	switch {
	case x > 1:
	case x > 1: // want `dupCase`
	}
	select {
	case <-c:
	case <-c: // want `dupCase: 'case <-c' is duplicated`
	}
}

func elses(a, b, c bool) {
	if a {
		println()
		if b {
		}
	} else { // want `elseif: can replace 'else \{if cond \{\}\}' with 'else if cond \{\}'`
		if c {
		}
	}
	if a {
		if c {
		}
	} else {
		if b {
		}
	}
	if a {
	} else {
		if b {
		} else {
			println()
		}
	}
	if a {
		println()
	} else {
		if x := b; x {
		}
	}
}

func chains(a, b, c bool, n int) int {
	if a {
	} else if b {
		println()
	}
	if a { // want `ifElseChain: rewrite if-else to switch statement`
		println(1)
	} else if b {
		println(2)
	} else if c {
		println(3)
	}
	if x := n; x > 0 {
		println(1)
	} else if b {
		println(2)
	} else {
		println(3)
	}
	if a {
		println(1)
	} else if x := n; x > 0 {
		println(2)
	} else {
		println(3)
	}
	if a { // want `ifElseChain`
		return 1
	} else if b {
		return 2
	} else {
		return 3
	}
}

// The if with a declaration starts no chain, but the one after its else does.
func innerChain(b, c bool, n int) {
	if x := n; x > 0 {
	} else if b { // want `ifElseChain`
		println(1)
	} else if c {
		println(2)
	} else {
		println(3)
	}
}

func singles(x int, y any, c chan int) {
	switch x { // want `singleCaseSwitch: should rewrite switch statement to if statement`
	case 1:
		for {
			break
		}
	}
	switch y.(type) { // want `singleCaseSwitch`
	case nil:
	}
	switch { // want `singleCaseSwitch: found switch with default case only`
	default:
	}
	switch x {
	case 1, 2:
	}
	switch x {
	case 1:
		if x > 0 {
			break
		}
	}
	switch y.(type) {
	case int, string:
	}
	select {
	case <-c:
	}
	switch x {
	}
}

func trueSwitches(x int) {
	switch true { // want `switchTrue: replace 'switch true \{\}' with 'switch \{\}'`
	case x > 0:
	case x < 0:
	}
	const yes = true
	switch yes {
	case x > 0:
	case x < 0:
	}
}

type pair struct{ v any }

func typeSwitches(v any, p pair) {
	switch v.(type) { // want `typeSwitchVar: 2 cases can benefit from type switch with assignment`
	case int:
		_, _ = v.(int)
		_ = v.(int)
	case fmt.Stringer:
		func() { _ = v.(fmt.Stringer) }()
	}
	switch v.(type) { // want `typeSwitchVar: 1 case`
	case int:
		_ = v.(int) // the parentheses change nothing
	case bool:
	}
	switch p.v.(type) { // want `typeSwitchVar: 1 case can`
	case int:
		_ = p.v.(int)
	case bool:
		_ = v.(bool)
	}
	switch v.(type) {
	case int:
		_ = v.(string)
	case string, bool:
		_ = v.(bool)
	default:
		_ = v.(int)
	}
}

func swaps(a, b int, x, y *int, s []int, i, j int) {
	tmp := a // want `valSwap: can re-write as .a, b = b, a.`
	a = b
	b = tmp
	switch {
	case i > j:
		t := s[i] // want `valSwap: can re-write as .s\[i\], s\[j\] = s\[j\], s\[i\].`
		s[i] = s[j]
		s[j] = t
	case i < j:
		t := *x // want `valSwap`
		*x = *y
		*y = t
	}
	var v int
	v = a
	a = b
	b = v
	other := a
	a, b = b, other
}

func keys(a, b string) {
	_ = map[string]int{"a ": 1, "b": 2}    // want `mapKey: suspicious whitespace in "a " key`
	_ = map[string]int{a: 1, b: 2, a: 3}   // want `mapKey: suspicious duplicate a key`
	_ = map[string]int{a + b: 1, a + b: 2} // want `mapKey: suspicious duplicate a \+ b key`
	_ = map[string]int{" a": 1, "b ": 2, "c": 3}
	_ = map[string]int{"a ": 1, "    ": 2}
	var notANumber float64
	_ = map[float64]int{notANumber: 1, notANumber: 2}
	_ = map[string]int{" ": 1, "b": 2}
	_ = map[string]string{"a": "x ", "b": "y"}
	_ = map[string]int{"a b": 1, "\ta": 2}
	next := func() string { return "" }
	_ = map[string]int{next(): 1, next(): 2}
}

func elseExits(c bool) {
	defer println()
	if c {
	} else {
		os.Exit(1) // want `exitAfterDefer`
	}
}

// The temporary or the index is read later, so neither can be written away.
func stillRead(a, b int, s string) (string, string) {
	tmp := a
	a = b
	b = tmp
	println(tmp, a, b)

	var x, y string
	i := strings.Index(s, ":")
	x, y = s[:i], s[i+1:]
	println(i)

	if j := strings.Index(s, "="); j >= 0 {
		x, y = s[:j], s[j+1:]
		println(j)
	}

	return x, y
}

// Implemented in assembly.
func bodiless(X int)

// Which types T covers is not known.
func genericOrder[T any](v any) {
	switch v.(type) {
	case T:
	case int:
	}
}
