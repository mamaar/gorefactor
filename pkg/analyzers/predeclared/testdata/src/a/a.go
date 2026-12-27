package a

import print "fmt" // want `print shadows a predeclared identifier`

type int8 struct{} // want `int8 shadows`

var new, other = 1, 2 // want `new shadows`

const fine, iota = 1, 2 // want `iota shadows`

type generic[any interface{}] struct { // want `any shadows`
	string string
	error
}

type closer interface {
	close()
}

type kinds func(uint int) (byte string) // want `uint shadows` `byte shadows`

func copy(cap int) (max int) { // want `copy shadows` `cap shadows` `max shadows`
	min, real := 1, 2 // want `min shadows` `real shadows`

	for _, clear := range []int{} { // want `clear shadows`
		print.Println(clear)
	}

	switch len := any(min + real).(type) { // want `len shadows`
	default:
		_ = len
	}

	func(complex int) {}(1) // want `complex shadows`

	panic := 1            // want `panic shadows`
	panic, rune := 2, 3   // want `rune shadows`
	_, _ = panic, rune

	s := struct{ make int }{}
	_ = s

recover:
	for {
		break recover
	}

	return
}

func (imag int8) m() {} // want `imag shadows`

func (int8) len()   {}
func (int8) print() {}
