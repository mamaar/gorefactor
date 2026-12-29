package fix

import stderrors "errors"

var errNamed = stderrors.New("named")

func named(err error) bool {
	return err == errNamed // want `errors.Is`
}

func hidden(err error, stderrors int) bool {
	return err == errNamed // want `errors.Is`
}
