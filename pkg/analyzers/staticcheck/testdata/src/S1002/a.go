package a

type flag bool

const raised flag = true

const yes = true

func f(b bool, m flag, i any) {
	_ = b == true   // want `should omit comparison to bool constant, can be simplified to b`
	_ = b != true   // want `simplified to !b`
	_ = false == b  // want `simplified to !b`
	_ = m != false  // want `simplified to m`
	_ = !b == false // want `simplified to b`
	_ = b == yes    // want `simplified to b`
	_ = m == raised
	_ = i == true
	_ = b == m.self()
}

func (f flag) self() bool { return bool(f) }

func comparisons(a, b int, c bool) {
	_ = a == b == false // want `simplified to !\(a == b\)`
	_ = (a == b) == false // want `simplified to !\(a == b\)`
	_ = false != (a < b)  // want `simplified to a < b`
	_ = !c == false       // want `simplified to c`
}
