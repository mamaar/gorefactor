// Package shadow declares errors, so the package of that name is out of reach.
package shadow

import "io"

var errors []error

func shadowed(err error) bool {
	errors = append(errors, err)

	return err == io.EOF // want `errors.Is`
}
