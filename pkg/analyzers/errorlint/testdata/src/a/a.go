package a

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"syscall"
)

var errX = errors.New("x")

const format = "a: %v"

type myError struct{}

func (*myError) Error() string { return "" }

type coded interface {
	error
	Code() int
}

type timeout interface{ Timeout() bool }

func get() error { return nil }

func wrap(err, other error, mine *myError, x any, args []any) {
	_ = fmt.Errorf("a: %v", err)           // want `%w`
	_ = fmt.Errorf("a: %s", mine)          // want `%w`
	_ = fmt.Errorf("a: %w %v", err, other) // want `%w`
	_ = fmt.Errorf("%v %v", err, other)    // want `%w`
	_ = fmt.Errorf("%[2]v %[1]d", 1, err)  // want `%w`
	_ = fmt.Errorf("%% %*d %v", 1, 2, err) // want `%w`
	_ = fmt.Errorf(format, err)            // want `%w`
	_ = fmt.Errorf("a: %p", get())         // want `%w`

	_ = fmt.Errorf("a: %w %w", err, other)
	_ = fmt.Errorf("a: %s %T", err.Error(), err)
	_ = fmt.Errorf("a: %v %v", x, 1)
	_ = fmt.Errorf("a: %v", args...)
	_ = fmt.Sprintf("a: %v", err)
}

func compare(err, other error, c coded, mine, theirs *myError, x any) {
	_ = err == errX                   // want `errors.Is`
	_ = err != io.EOF                 // want `errors.Is`
	_ = errX == err                   // want `errors.Is`
	_ = err == other                  // want `errors.Is`
	_ = c == errX                     // want `errors.Is`
	_ = mine == errX                  // want `errors.Is`
	_ = x == errX                     // want `errors.Is`
	_ = err == sql.ErrNoRows          // want `errors.Is`
	_ = err == context.Canceled       // want `errors.Is`

	_ = err == nil
	_ = nil != err
	_ = c == c
	_ = mine == theirs
	_ = err.Error() == "x"

	switch err {
	case nil:
	case errX, io.EOF: // want `errors.Is`
	case io.ErrClosedPipe:
	}

	switch err {
	case nil:
	}

	switch {
	case err == errX: // want `errors.Is`
	}
}

func assert(err error, c coded, x any) {
	_, _ = err.(*myError) // want `errors.As`
	_, _ = (err).(coded)  // want `errors.As`

	switch err.(type) { // want `errors.As`
	}

	switch e := get().(type) { // want `errors.As`
	default:
		_ = e
	}

	_, _ = err.(timeout)
	_, _ = x.(*myError)
	_, _ = c.(interface{ error })
}

// Is and As are where errors.Is and errors.As look.
func (*myError) Is(target error) bool {
	_, _ = target.(*myError)

	return target == errX
}

func Is(err, target error) bool {
	return err == target // want `errors.Is`
}

type stream interface{ io.Reader }

type embedding struct{ *strings.Reader }

func receivers(s stream, c io.ReadCloser, e embedding, server http.Server, r io.Reader, b []byte) {
	_, custom := s.Read(b)
	_ = custom == io.EOF // want `errors.Is`

	_, promoted := e.Read(b)
	_ = promoted == io.EOF // want `errors.Is`

	_, closer := c.Read(b)
	_ = closer == io.EOF

	_ = server.ListenAndServe() == http.ErrServerClosed

	_, short := io.ReadFull(r, b)
	if short == io.EOF {
		short = io.ErrUnexpectedEOF
	}

	_ = short == io.EOF
}

func cleared(r io.Reader, b []byte) {
	_, err := r.Read(b)
	if len(b) > 0 {
		err = nil
	}

	_ = err == io.EOF
}

// What a parameter held before is unknown.
func replaced(err error) {
	if err == errX { // want `errors.Is`
		err = os.ErrClosed
	}

	println(err)
}

func unwrapped(r io.Reader, f *os.File, buf *bytes.Buffer, row *sql.Row, server *http.Server, ctx context.Context, b []byte) {
	_, err := r.Read(b)
	_ = err == io.EOF

	alias := err
	_ = alias == io.EOF

	func() { _ = err == io.EOF }()

	switch err {
	case io.EOF:
	case errX: // want `errors.Is`
	}

	var assigned error
	_, assigned = f.Read(b)
	_ = assigned == io.EOF

	_, full := io.ReadFull(r, b)
	_ = full == io.ErrUnexpectedEOF

	_, line := buf.ReadString('x')
	_ = line == io.EOF

	_ = row.Scan() == sql.ErrNoRows
	_ = server.ListenAndServe() != http.ErrServerClosed
	_ = ctx.Err() == context.DeadlineExceeded
	_ = syscall.Close(0) == syscall.EINTR

	_, open := os.Open("")
	_ = open == syscall.ENOENT // want `errors.Is`

	_, mixed := r.Read(b)
	mixed = get()
	_ = mixed == io.EOF // want `errors.Is`

	_, all := io.ReadAll(r)
	_ = all == io.EOF // want `errors.Is`
}

type wrapping struct{ err error }

func (w wrapping) Error() string { return "" }

func (w wrapping) Unwrap() error { return w.err }

func madeInPlace(r io.Reader, b []byte) {
	_, err := r.Read(b)
	if len(b) > 0 {
		err = &myError{}
	}

	_ = err == io.EOF

	_, wrapped := r.Read(b)
	wrapped = wrapping{wrapped}
	_ = wrapped == io.EOF // want `errors.Is`

	var only error = nil
	only = &myError{}
	_ = only == io.EOF // want `errors.Is`
}
