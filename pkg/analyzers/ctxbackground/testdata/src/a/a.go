package a

import (
	"context"
	stdctx "context"
	"time"
)

type alias = context.Context

func use(context.Context) {}

func direct(ctx context.Context) {
	use(context.Background()) // want `context.Background\(\) ignores the parameter ctx: use ctx`
	use(context.TODO())       // want `context.TODO\(\) ignores the parameter ctx: use ctx`
}

func derived(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second) // want `use ctx`
	defer cancel()

	use(ctx)
}

func renamedImport(c alias) {
	use(stdctx.Background()) // want `stdctx.Background\(\) ignores the parameter c: use c`
}

func secondParam(n int, _, parent context.Context) {
	use(context.Background()) // want `use parent`
}

func unnamed(context.Context) {
	use(context.Background()) // want `context.Background\(\) ignores the context parameter: name it and use it`
}

func blank(_ context.Context) {
	use(context.Background()) // want `name it and use it`
}

func outlives(ctx context.Context) {
	go use(context.Background())    // want `use context.WithoutCancel\(ctx\)`
	defer use(context.Background()) // want `use context.WithoutCancel\(ctx\)`

	_ = func() {
		use(stdctx.Background()) // want `use stdctx.WithoutCancel\(ctx\)`
	}
}

func afterDone(ctx context.Context) {
	use(context.Background()) // want `: use ctx`

	select {
	case <-ctx.Done():
		use(context.Background()) // want `use context.WithoutCancel\(ctx\)`
	default:
	}
}

func afterErr(ctx context.Context) {
	if ctx.Err() != nil {
		use(context.Background()) // want `use context.WithoutCancel\(ctx\)`
	}
}

func literalWithOwnContext(ctx context.Context) {
	go func(inner context.Context) {
		use(context.Background()) // want `use inner`
	}(ctx)
}

func literalOnly() {
	_ = func(ctx context.Context) {
		use(context.Background()) // want `use ctx`
	}
}

func nilGuard(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}

	use(ctx)
}

func overwritten(ctx context.Context) {
	ctx = context.Background() // want `context.Background\(\) ignores the parameter ctx$`

	use(ctx)
}

func shadowed(ctx context.Context) {
	{
		ctx := 1
		_ = ctx

		use(context.Background()) // want `context.Background\(\) ignores the parameter ctx$`
	}
}

func suppressed(ctx context.Context) {
	use(context.Background()) //nolint:ctxbackground // deliberate
}

func noParam() {
	use(context.Background())
}

func variadic(ctxs ...context.Context) {
	use(context.Background())
}

type fake struct{}

func (fake) Background() context.Context { return nil }

func otherBackground(ctx context.Context) {
	use(fake{}.Background())
}

func init() {
	use(context.Background())
}

func _(ctx context.Context) {
	use(context.Background()) // want `use ctx`
}

type server struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func startsGoroutine(ctx context.Context) {
	background, _ := context.WithCancel(context.Background()) // want `use context.WithoutCancel\(ctx\)`
	go use(background)
}

func (s *server) storesInField(ctx context.Context) {
	s.ctx, s.cancel = context.WithCancel(context.Background()) // want `use context.WithoutCancel\(ctx\)`
	_ = &server{ctx: context.Background()}                     // want `use context.WithoutCancel\(ctx\)`
}
