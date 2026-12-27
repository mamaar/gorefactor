package a

import "context"

type key string

type k struct{ a int }

func f(ctx context.Context, s string, n key) {
	context.WithValue(ctx, "k", 1)        // want `should not use built-in type string as key`
	context.WithValue(ctx, s, 1)          // want `should not use built-in type string as key`
	context.WithValue(ctx, 1, 1)          // want `should not use built-in type int as key`
	context.WithValue(ctx, []int{}, 1)    // want `keys must be comparable`
	context.WithValue(ctx, struct{}{}, 1) // want `should not use built-in type struct\{\} as key`
	context.WithValue(ctx, n, 1)
	context.WithValue(ctx, k{}, 1)
	context.WithValue(ctx, key("x"), 1)
}
