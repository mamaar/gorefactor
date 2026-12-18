package a

import "context"

func f() { // want `function creates context internally instead of accepting context.Context parameter`
	use(context.Background())
}

func g(ctx context.Context) {
	use(ctx)
}

func use(ctx context.Context) {}
