package a

import (
	"context"
	"os"
	"testing"
)

func use(...any) {}

const none = ""

func TestA(t *testing.T) {
	os.MkdirTemp("", "x")    // want `os\.MkdirTemp\(\) could be replaced by t\.TempDir\(\) in TestA`
	os.MkdirTemp("dir", "x") // want `t\.TempDir`
	os.Setenv("a", "b")      // want `t\.Setenv`
	os.Chdir("x")            // want `t\.Chdir`
	os.CreateTemp("", "")    // want `os\.CreateTemp\(t\.TempDir\(\), \.\.\.\)`
	os.CreateTemp(none, "")  // want `os\.CreateTemp\(t\.TempDir\(\), \.\.\.\)`
	defer os.Setenv("a", "") // want `t\.Setenv`
	set := os.Setenv         // want `t\.Setenv`
	use(set)

	os.CreateTemp("dir", "")
	use(os.TempDir(), context.Background())
}

func named(x *testing.T)        { os.Setenv("a", "b") } // want `x\.Setenv\(\) in named`
func interfaces(tb testing.TB)  { os.Chdir("b") }       // want `tb\.Chdir`
func later(n int, b *testing.B) { os.Setenv("a", "b") } // want `b\.Setenv`
func fuzz(f *testing.F)         { os.Setenv("a", "b") } // want `f\.Setenv`
func unnamed(*testing.T)        { os.Setenv("a", "b") } // want `<t/b>\.Setenv`

func inner(t *testing.T) {
	func() { os.Setenv("a", "b") }()              // want `t\.Setenv\(\) in inner`
	func(x *testing.T) { os.Setenv("a", "b") }(t) // want `x\.Setenv\(\) in anonymous function`
}

func plain()                { os.Setenv("a", "b") }
func TestMain(m *testing.M) { os.Setenv("a", "b") }

// A parallel test and its subtests may not change the process.
func TestParallel(t *testing.T) {
	t.Parallel()
	os.Setenv("a", "b")
	os.Chdir("x")
	os.MkdirTemp("", "x") // want `t\.TempDir`
}

func TestParallelSubtests(t *testing.T) {
	t.Run("", func(t *testing.T) {
		t.Parallel()
	})
	os.Setenv("a", "b")
}
