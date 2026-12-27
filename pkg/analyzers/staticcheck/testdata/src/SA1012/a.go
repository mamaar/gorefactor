package a

import (
	"context"
	"database/sql"
)

type key struct{}

func take(ctx context.Context, n int) {}

func later(n int, ctx context.Context) {}

func many(ctxs ...context.Context) {}

func f(db *sql.DB) {
	take(nil, 1)                     // want `do not pass a nil Context`
	db.PingContext(nil)              // want `do not pass a nil Context`
	context.WithValue(nil, key{}, 1) // want `do not pass a nil Context`
	later(1, nil)
	many(nil)
	take(context.TODO(), 1)
	_ = context.Context(nil)
}
