//go:build go1.23

package a

import (
	"os"
	"testing"
)

// t.Chdir came with Go 1.24.
func old(t *testing.T) {
	os.Chdir("x")
	os.Setenv("a", "b") // want `t\.Setenv`
}
