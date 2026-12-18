package a

import "context"

func five(a, b, c, d int, rest ...int) {}

func six(ctx context.Context, a, b int, c string, d, e int) {} // want `six has 6 parameters, more than 5: group them in a struct`

func unnamed(int, int, int, int, int, int) {} // want `unnamed has 6 parameters`

func kept(a, b, c, d, e, f int) {} //nolint:paramcount // mirrors the C API

type T struct{}

func (T) Many(a, b, c, d, e, f int) {} // want `T.Many has 6 parameters`

type Doer interface {
	Do(a, b, c, d, e, f int) // want `Doer.Do has 6 parameters`
}

func (T) Do(a, b, c, d, e, f int) {}
