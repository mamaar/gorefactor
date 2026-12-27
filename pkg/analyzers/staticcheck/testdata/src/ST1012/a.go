package a

import (
	"errors"
	"fmt"
)

var (
	xbad   = errors.New("x") // want `error var xbad should have name of the form errFoo`
	Bad    = fmt.Errorf("x") // want `error var Bad should have name of the form ErrFoo`
	ErrOK  = errors.New("x")
	errOK  = fmt.Errorf("x")
	_      = errors.New("x")
	ba, bb = errors.New("x"), errors.New("y") // want `var ba ` `var bb `
)

var typed error = errors.New("x") // want `var typed `

type e struct{}

func (e) Error() string { return "" }

var other = e{}

func f() {
	bad := errors.New("x")
	_ = bad
}
