package a

type strict bool

type alias = bool

func Copy(src string, force bool) {} // want `Copy takes the bool force: split it in two or take an options struct`

func Sync(src string, force, dry bool) {} // want `Sync takes the bools force, dry: take an options struct`

func Unnamed(bool) {} // want `Unnamed takes a bool: split it in two or take an options struct`

func Aliased(b alias) {} // want `Aliased takes the bool b`

func Generic[T any](v T, b bool) {} // want `Generic takes the bool b`

func NamedType(s strict) {}

func Pointer(b *bool) {}

func Variadic(bs ...bool) {}

func Result() (ok bool) { return true }

func unexported(b bool) {}

func Kept(b bool) {} //nolint:boolparam // API

type T struct{}

func (T) Run(fast bool) {} // want `T.Run takes the bool fast`

type hidden struct{}

func (hidden) Run(fast bool) {}

type Runner interface {
	Start(now bool) // want `Runner.Start takes the bool now`
}

// The signature is the interface's.
func (T) Start(now bool) {}
