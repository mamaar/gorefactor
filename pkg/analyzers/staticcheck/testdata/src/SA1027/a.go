package a

import "sync/atomic"

type s struct {
	a bool
	n int64
}

func f(x *s) {
	atomic.AddInt64(&x.n, 1) // want `address of non 64-bit aligned field n passed to sync/atomic.AddInt64`
}

// Where the word lies depends on T.
type generic[T any] struct {
	a T
	n int64
}

func g[T any](x *generic[T]) {
	atomic.AddInt64(&x.n, 1)
}
