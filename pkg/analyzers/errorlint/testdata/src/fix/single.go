package fix

import "io" // the only import

func single(err error) bool {
	return err == io.EOF // want `errors.Is`
}
