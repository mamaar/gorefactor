package a

import (
	"errors"
	"io"
	"io/fs"
	"os"
)

var errMine = errors.New("mine")

func f(err error, want []error) {
	_ = errors.Is(io.EOF, err)      // want `arguments have the wrong order`
	_ = errors.Is(os.ErrExist, err) // want `arguments have the wrong order`
	_ = errors.Is(err, io.EOF)
	_ = errors.Is(fs.ErrExist, os.ErrExist)
	_ = errors.Is(errMine, err)
	_ = errors.Is(io.EOF, want[0]) // want `arguments have the wrong order`
}
