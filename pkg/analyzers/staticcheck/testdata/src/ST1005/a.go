package a

import (
	"errors"
	"fmt"
)

type Widget struct{}

func (Widget) Listen() {}

func Frob() {}

const message = "Constant message"

var Global int

func f() {
	errors.New("Capital word")        // want `error strings should not be capitalized`
	fmt.Errorf("Capital %d", 1)       // want `capitalized`
	errors.New(message)               // want `capitalized`
	errors.New("B type")              // want `capitalized`
	errors.New("Capital: thing")      // want `capitalized`
	errors.New("Capital's thing")     // want `capitalized`
	errors.New("Global is bad")       // want `capitalized`
	errors.New("A_b thing")           // want `capitalized`
	errors.New("ends.")               // want `error strings should not end with punctuation or newlines`
	errors.New("ends:")               // want `punctuation`
	errors.New("Capital word!")       // want `punctuation`
	fmt.Errorf("ends %d\n", 1)        // want `punctuation`
	errors.New("split " + "message.") // want `punctuation`
	errors.New("ends?")
	errors.New("")
	errors.New("Single")
	errors.New("HTTP thing")
	errors.New("IPv4 thing")
	errors.New("X509 thing")
	errors.New("MarshalJSON broke it")
	errors.New("(Capital) thing")
	errors.New("Widget is broken")
	errors.New("Frob is broken")
	errors.New("Frob() is broken")
	errors.New("Listen failed")
	fmt.Errorf("Accept(%q): %v", 1, 2)
}
