package a

import (
	"errors"
	"strings"
	"sync"
)

func use(...any) {}

func get() (int, error) { return 0, nil }

type S struct{ a, b int }

type T int

func (*S) Error() string { return "" }

func cuddled(x, y int) {
	a := 1
	b := 2
	if a > 0 { // want `\(no shared variables above if\)`
		use()
		use(b)
	}
	c := 1 // want `\(invalid statement above assign\)`
	d := 2 // want `\(too many statements above if\)`
	if c+d > 0 {
	}
	use(x)     // want `\(invalid statement above expr\)`
	if x > 0 { // want `\(invalid statement above if\)`
	}

	e := 1
	if y > 0 {
		e++
	}

	f := 1
	if y > 0 { // want `\(no shared variables above if\)`
		use(y)
		use(f)
	}

	g := 1
	if y > 0 {
	} else if g > 0 {
	}

	h := len("")
	if len("x") > 0 {
		use(h)
	}

	i := T(1)
	if T(2) > 0 { // want `\(no shared variables above if\)`
		use()
		use(i)
	}

	j := strings.ToUpper("a")
	if strings.HasPrefix("x", "y") { // want `\(no shared variables above if\)`
		use()
		use(j)
	}

	k := func() { use(y) }
	if y > 0 { // want `\(no shared variables above if\)`
		use()
		use(k)
	}
}

func loops(x int, ch chan int) {
	a := 1
	for j := a; j < 2; j++ {
	}

	b := 1
	for range x { // want `\(no shared variables above range\)`
		use()
		use(b)
	}

	c := 1
	switch x { // want `\(no shared variables above switch\)`
	case 1:
		c++
	}

	d := 1
	switch x {
	case d:
	}

	var u any
	switch v := u.(type) {
	default:
		use(v)
	}

	e := 1
	select { // want `\(no shared variables above select\)`
	case <-ch:
		e++
	}

	f := 1
	ch <- f

	use(f)
	ch <- f // want `\(invalid statement above send\)`
}

func calls(x int, err error, mu *sync.Mutex) {
	a := 1
	defer use(x) // want `\(no shared variables above defer\)`
	defer use(a)

	b := 1
	go func() {
		b++
	}()

	c := 1
	go use(x) // want `\(no shared variables above go\)`
	use(c)    // want `\(invalid statement above expr\)`

	if err != nil {
		return
	}
	defer use(1) // want `\(no shared variables above defer\)`

	d := 1
	if err != nil { // want `\(no shared variables above if\)`
		return
	}
	defer use(1)

	mu.Lock()
	if x > 0 {
		use(d)
	}
	mu.Unlock()

	e := 1
	mu.Lock() // want `\(no shared variables above expr\)`
	defer mu.Unlock()

	use(e)
}

func assignments(x int, s []int) {
	use(x)
	x = 2
	use(s) // want `\(no shared variables above expr\)`
	x = 3  // want `\(invalid statement above assign\)`
	use(x)
	x++

	if x > 0 {
	}
	x++ // want `\(invalid statement above inc-dec\)`

	y := 1
	s = append(s, 2) // want `\(no shared variables above append\)`
	s = append(s, 3)
	z := 1
	s = append(s, y, z)

	var w int
	w = 1
	use(w)
}

func long() int {
	x := 1
	x++
	return x // want `\(too many lines above return\)`
}

func short() int {
	x := 1
	return x
}

func jumps(x int) {
	for {
		x++
		x++
		break // want `\(too many lines above branch\)`
	}
	x++ // want `\(invalid statement above inc-dec\)`
L: // want `\(never cuddle label\)`
	use(x)
	goto L // want `\(too many lines above branch\)`
}

func checks() error {
	_, err := get() // want +1 `unnecessary whitespace \(err\)`

	if err != nil {
		return err
	}

	_, err = get()

	// A comment keeps them apart.
	if err != nil {
		return err
	}

	_, err = get()

	if errors.Is(err, nil) {
		return err
	}

	return nil
}

func edges(x int) { // want +1 `unnecessary whitespace \(leading-whitespace\)`

	switch x { // want +1 `\(leading-whitespace\)`

	case 1: // want +1 `\(leading-whitespace\)`

		use(x)

	}

	if x > 0 {
		// want +1 `\(leading-whitespace\)`

		use(x) // want +1 `unnecessary whitespace \(trailing-whitespace\)`

	}

	// Comments apart from each other are left alone.
	if x > 0 {
		// One.

		// Two.
		use(x)
	}
}

func more(mu *sync.Mutex, s []int, x int) {
	mu.Lock()
	s = append(s, x) // want `\(no shared variables above append\)`
	mu.Unlock()

	if x > 0 { // want +1 `\(leading-whitespace\)`

		// want +1 `\(leading-whitespace\)`

		use(s)
	}

again:
	y := x
	if y > 0 {
		goto again
	}
}
