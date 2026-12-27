package a

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"hash"
	"hash/crc32"
	"hash/maphash"
	"io"
	mr "math/rand"
	"os"
	"strings"
)

type pointerError struct{}

func (*pointerError) Error() string { return "" }

type valueError struct{}

func (valueError) Error() string { return "" }

type wrapper interface{ error }

type alias = error

func one() error                 { return nil }
func last() (int, error)         { return 0, nil }
func first() (error, int)        { return nil, 0 }
func concrete() *pointerError    { return nil }
func value() valueError          { return valueError{} }
func embedded() wrapper          { return nil }
func aliased() alias             { return nil }
func list() []error              { return nil }
func generic[T error]() (x T)    { return }
func pass(func() error) func()   { return nil }

type buffer struct{ *bytes.Buffer }

type hasher interface{ hash.Hash32 }

type writer struct {
	io.Writer
	call func() error
}

func received(errs chan error, done chan struct{}) {
	<-errs   // want `unchecked error`
	<-done

	select {
	case <-errs: // want `unchecked error`
	case err := <-errs:
		println(err)
	}
}

func dropped(w writer, c io.Closer, x any) {
	one()                                    // want `unchecked error`
	last()                                   // want `unchecked error`
	first()                                  // want `unchecked error`
	concrete()                               // want `unchecked error`
	value()                                  // want `unchecked error`
	embedded()                               // want `unchecked error`
	aliased()                                // want `unchecked error`
	generic[error]()                         // want `unchecked error`
	(one())                                  // want `unchecked error`
	w.call()                                 // want `unchecked error`
	w.Write(nil)                             // want `unchecked error`
	c.Close()                                // want `unchecked error`
	x.(io.Closer).Close()                    // want `unchecked error`
	go one()                                 // want `unchecked error`
	defer c.Close()                          // want `unchecked error`
	func() error { return nil }()            // want `unchecked error`
	recover()                                // want `unchecked error`
	defer recover()                          // want `unchecked error`

	list()
	pass(one)()
	_ = one()
	n, _ := last()
	println(n, one())
}

func printing(w io.Writer, sb *strings.Builder, bb bytes.Buffer, f *os.File) {
	fmt.Println()
	fmt.Printf("")
	fmt.Print()
	fmt.Fprint(sb)
	fmt.Fprintf(&bb, "")
	fmt.Fprintln((os.Stderr))
	fmt.Fprint(w)         // want `unchecked error`
	fmt.Fprint(os.Stdout) // want `unchecked error`
	fmt.Fprint(f)         // want `unchecked error`
	fmt.Errorf("")        // want `unchecked error`
}

func neverFail(sb *strings.Builder, bb *bytes.Buffer, b buffer, h hasher, mh *maphash.Hash, r *mr.Rand, pr *io.PipeReader, pw *io.PipeWriter) {
	sb.WriteString("")
	sb.WriteByte(0)
	bb.Write(nil)
	bb.WriteRune(0)
	b.WriteString("")
	(*strings.Builder).WriteString(sb, "")
	rand.Read(nil)
	mr.Read(nil)
	r.Read(nil)
	sha256.New().Write(nil)
	crc32.NewIEEE().Write(nil)
	h.Write(nil)
	mh.Write(nil)
	mh.WriteByte(0)
	mh.WriteString("")
	pr.CloseWithError(nil)
	pw.CloseWithError(nil)

	bb.ReadByte()              // want `unchecked error`
	pr.Close()                 // want `unchecked error`
	io.WriteString(sb, "")     // want `unchecked error`
}
