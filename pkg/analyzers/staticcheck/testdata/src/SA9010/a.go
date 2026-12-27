package a

import "testing"

type t struct{}

func (t) Lock() func() { return func() {} }

func setup() func() { return func() {} }

func traced() (func(), error) { return nil, nil }

func adder() func(int) { return nil }

func f(x t, tb testing.TB) {
	defer setup()  // want `deferred return function not called`
	defer x.Lock() // want `deferred return function not called`
	defer traced()
	defer adder()
	defer setup()()
	defer println()
}
