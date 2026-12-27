package a

import "runtime"

type t struct{ n int }

func f() {
	x := &t{}
	runtime.SetFinalizer(x, func(*t) { println(x.n) }) // want `the finalizer closes over the object, preventing the finalizer from ever running`
	runtime.SetFinalizer(x, func(y *t) { println(y.n) })
	runtime.SetFinalizer(x, nil)

	named := func(*t) { println(x.n) }
	runtime.SetFinalizer(x, named) // want `the finalizer closes over the object`
}
