package b

import (
	"fmt"
	"runtime"
	"sync"
)

type T struct {
	m map[string]int
	s []int
	p *T
	f int
}

type C struct{ f int }

func (c *C) Close()          {}
func (c C) String() string   { return "c" }
func (c *C) Set()            { c.f = 1 }

var global int

func source() map[string]int { return nil }
func sliceSource() []int     { return nil }

func reads() int {
	a := 0
	a++
	return a
}

func blank() {
	a := 0
	a++
	_ = a
}

func closureRead() func() int {
	a := 0
	a++
	return func() int { return a }
}

func deferRead() {
	a := 0
	defer func() { fmt.Println(a) }()
	a++
}

func addressTaken() {
	a := 0
	p := &a
	a++
	*p = 2
}

func pointerMethod() {
	var c C
	c.f = 1
	c.Set()
	var d C
	d.f = 2
	d.Close()
	var e C
	e.f = 3
	fmt.Println(e)
	var f C
	f.f = 4
	fmt.Println(f.String())
}

func foreignMap() {
	m := source()
	m["a"] = 1
	var n map[string]int
	n = source()
	n["a"] = 2
	var nilMap map[string]int
	defer func() { recover() }()
	nilMap["a"] = 3
}

func storedMap(t *T) map[string]int {
	m := make(map[string]int)
	m["a"] = 1
	t.m = m
	n := make(map[string]int)
	o := n
	n["a"] = 1
	_ = o
	p := make(map[string]int)
	p["a"] = 1
	return p
}

func foreignSlice() {
	s := sliceSource()
	s = append(s, 1)
	t := make([]int, 1, 10)
	u := t[:1]
	u = append(u, 2)
	fmt.Println(t)
}

func elements() {
	var arr [3]int
	arr[0] = 1
	s := make([]int, 2)
	s[0] = 1
	var t T
	t.m = make(map[string]int)
	t.m["a"] = 1
	t.s = make([]int, 1)
	t.s[0] = 1
	u := &T{}
	u.f = 1
	var v T
	v.p = &T{}
	v.p.f = 2
}

func shadow() int {
	x := 1
	{
		x := 2
		x++
		_ = x
	}
	return x
}

func param(p int) (r int) {
	p++
	r++
	return
}

func packageVar() {
	global++
}

func mutex() {
	var mu sync.Mutex
	mu.Lock()
	var n int
	n++
	fmt.Println(n)
}

func inLoop(items []string) {
	total := 0
	for _, it := range items {
		total += len(it)
	}
	fmt.Println(total)
}

func goRead() {
	n := 0
	n++
	done := make(chan bool)
	go func() { fmt.Println(n); done <- true }()
	<-done
}

func outerReadByLiveInner() int {
	x := 1
	{
		x := x + 1
		x++
		fmt.Println(x)
	}
	return 0
}

func valueMethods() {
	var c C
	c.f = 1
	fmt.Println(c.String())
	fmt.Println(&c)
	var d C
	d.f = 1
	defer d.Close()
}

func selfFeedsCall(s []int) {
	w := map[int]bool{}
	w = grow(w)
	acc := 0
	acc = sum(acc)
}

func grow(m map[int]bool) map[int]bool { return m }
func sum(n int) int                    { return n }

func aliasedAppend() {
	base := make([]int, 1, 8)
	alias := base[:1]
	alias = append(alias, 1)
	fmt.Println(base[:2])
}

func structsCopied() T {
	var t T
	t.f = 1
	u := t
	return u
}

func capturedPointer() {
	var n int
	p := &n
	n++
	fmt.Println(*p)
}

func swapKeepsOne() int {
	x, y := 1, 2
	x, y = y, x
	return y
}

func blankKeeps() {
	m := make(map[string]int)
	m["a"]++
	_ = m
	var s []int
	s = append(s, 1)
	var _ = s
	var t T
	t.f = 1
	_, _ = t, m
}

func keepAliveIsARead(p *T) {
	var held []*T
	held = append(held, p)
	runtime.KeepAlive(held)
}

func groupedShared(args []int) {
	g := map[string][]int{"a": args}
	g["a"] = append(g["a"], 1)
}
