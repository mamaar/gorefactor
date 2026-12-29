package fix

import (
	"fmt"
	"io"
)

var errX = fmt.Errorf("x")

type myError struct{ code int }

func (*myError) Error() string { return "" }

func get() error { return nil }

func compare(err, other error, mine *myError, x any) {
	if err == errX { // want `errors.Is`
		return
	}

	if err != io.EOF && !(errX == (err)) { // want `errors.Is` `errors.Is`
		return
	}

	_ = get() == errX // want `errors.Is`
	_ = mine == errX  // want `errors.Is`

	// Which side is the target is not known.
	_ = err == other // want `errors.Is`

	// errors.Is takes no any.
	_ = x == errX // want `errors.Is`

	// The comparison takes the type of flag, the result of errors.Is does not.
	type flag bool
	var f flag = err == errX // want `errors.Is`
	_ = f

	_ = err == // want `errors.Is`
		// kept
		errX
}

func switches(err, other error) {
	switch err {
	case nil:
	case errX, io.EOF: // want `errors.Is`
	case io.ErrClosedPipe:
	default:
	}

	switch err := get(); err {
	case errX: // want `errors.Is`
		_ = err
	}

	// get would run once for each case.
	switch get() {
	case errX: // want `errors.Is`
	}

	switch err {
	case errX, other: // want `errors.Is`
	}
}

var anything any

func switchOnAny(err error) {
	switch err {
	case anything: // want `errors.Is`
	}
}

func assertions(err error) int {
	mine, ok := err.(*myError) // want `errors.As`
	if ok {
		return mine.code
	}

	coded, ok2 := err.(*myError) // want `errors.As`
	if !ok2 || coded.code == 0 {
		return 0
	}

	switch {
	default:
		inCase, ok := err.(*myError) // want `errors.As`
		if ok && inCase.code == 1 {
			return 1
		}
	}

	return 0
}

func assertionsLeft(err error) {
	// ok is read again.
	again, ok := err.(*myError) // want `errors.As`
	if ok {
		_ = again
	}

	_ = ok

	// ok3 is not what the condition evaluates first.
	late, ok3 := err.(*myError) // want `errors.As`
	if late != nil && ok3 {
		return
	}

	// mine2 would live on after the if.
	if mine2, ok := err.(*myError); ok { // want `errors.As`
		_ = mine2
	}

	between, ok4 := err.(*myError) // want `errors.As`
	err = nil
	if ok4 {
		_ = between
	}

	var assigned *myError
	assigned, ok5 := err.(*myError) // want `errors.As`
	if ok5 {
		_ = assigned
	}

	_ = err.(*myError) // want `errors.As`

	func() {
		// The new err would hide the one asserted on.
		err, ok := err.(*myError) // want `errors.As`
		if ok {
			_ = err
		}
	}()

	{
		both, ok := err.(*myError) // want `errors.As`
		if ok {
			_, _ = both, ok
		}
	}

	switch err.(type) { // want `errors.As`
	}

	_ = fmt.Errorf("a: %v", err) // want `%w`
}
