package a

import "errors"

var errTest = errors.New("Capital word") // want `capitalized`

var table = []any{
	errors.New("Capital word"), // want `capitalized`
	func() error { return errors.New("Capital word.") },
}

// Tests make up errors that nobody reads.
func helper() error { return errors.New("Capital word.") }
