package a

import (
	"context"
	"testing"
	"testing/synctest"
)

func use(...any) {}

func noHelper(t *testing.T) { t.Log() }        // want `test helper function should start from t\.Helper\(\)`
func wrongName(tt *testing.T) { tt.Helper() } // want `parameter \*testing\.T should have name t`
func late(n int, t *testing.T) { t.Helper() } // want `parameter \*testing\.T should be the first or after context\.Context`
func behindContext(ctx context.Context, t *testing.T) { t.Helper() }

func all(n int, x *testing.B) {} // want `have name b` `the first or after` `start from b\.Helper`

func interfaces(x testing.TB) { x.Helper() } // want `parameter testing\.TB should have name tb`
func fuzz(f *testing.F)       {}             // want `start from f\.Helper`
func both(t *testing.T, b *testing.B) {} // want `start from t\.Helper` `\*testing\.B should be the first` `start from b\.Helper`
func twice(a, b *testing.T) { a.Helper() } // want `\*testing\.T should have name t`

func unnamed(*testing.T)      {}
func blank(_ *testing.T)      {}
func value(t testing.T)       {}
func generic[T testing.TB](t T) {}

func second(t *testing.T) { // want `start from t\.Helper`
	t.Parallel()
	t.Helper()
}

func deferred(t *testing.T) { // want `start from t\.Helper`
	defer t.Helper()
}

type suite struct{}

func (suite) method(t *testing.T)  {}
func (suite) helper(t *testing.T)  {} // want `start from t\.Helper`
func (suite) TestIt(t *testing.T)  {}
func Test(t *testing.T)            {}
func TestName(x *testing.T)        {}
func BenchmarkName(x *testing.B)   {}
func FuzzName(x *testing.F)        {}
func ExampleName(t *testing.T)     {} // want `start from t\.Helper`
func passed(x *testing.T)          {}
func bench(x *testing.B)           {}
func fuzzed(x *testing.T, b []byte) {}

func factory(t *testing.T) func(*testing.T) { // want `start from t\.Helper`
	return func(x *testing.T) {}
}

func subtests(x *testing.T, b *testing.B, f *testing.F) { // want `should have name t` `start from t\.Helper` `b\.Helper` `\*testing\.B should be the first` `f\.Helper` `\*testing\.F should be the first`
	x.Run("a", passed)
	x.Run("b", func(q *testing.T) {})
	x.Run("c", suite{}.method)
	x.Run("d", factory(x))
	b.Run("e", bench)
	f.Fuzz(fuzzed)
	f.Fuzz(func(q *testing.T, s string) {})

	g := func(q *testing.T) {} // want `should have name t` `start from t\.Helper`
	x.Run("g", g)
	synctest.Test(x, func(q *testing.T) {})

	use(func(t *testing.T) {}) // want `start from t\.Helper`
}

var assigned = func(t *testing.T) {} // want `start from t\.Helper`
