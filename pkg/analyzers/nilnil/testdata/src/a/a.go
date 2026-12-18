package a

import "errors"

type T struct{}

func find(ok bool) (*T, error) {
	if !ok {
		return nil, nil // want `return of nil values with a nil error`
	}
	return &T{}, nil
}

func fail() (*T, error) {
	return nil, errors.New("fail")
}
