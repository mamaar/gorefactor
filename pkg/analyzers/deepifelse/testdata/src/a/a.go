package a

import "errors"

func f(a, b, c bool) error {
	if a { // want `deep if-else chain \(depth 3\) should use early returns`
		if b {
			if c {
				work()
				return nil
			} else {
				work()
				work()
				return errors.New("no c")
			}
		} else {
			work()
			work()
			return errors.New("no b")
		}
	} else {
		work()
		work()
		return errors.New("no a")
	}
}

func shallow(a bool) error {
	if a {
		return nil
	}
	return errors.New("no a")
}

func work() {}
