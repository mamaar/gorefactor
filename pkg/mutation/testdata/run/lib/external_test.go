package lib_test

import (
	"testing"

	"example.com/run/lib"
)

func TestSame(t *testing.T) {
	if !lib.FromOutside(2, 2) {
		t.Error("wrong")
	}
}

func TestParallel(t *testing.T) {
	t.Parallel()

	if lib.FromParallel(2, 2) {
		t.Error("wrong")
	}
}
