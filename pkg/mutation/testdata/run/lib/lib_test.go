package lib

import (
	"os"
	"testing"
)

func TestChecked(t *testing.T) {
	if !Checked(1, 2) || Checked(2, 2) {
		t.Error("wrong")
	}
}

func TestUnchecked(t *testing.T) { Unchecked(2, 1) }

func TestCountdown(t *testing.T) {
	if Countdown(3) != 0 {
		t.Error("wrong")
	}
}

func TestBackground(t *testing.T) {
	if Background([]int{1, 2}) != 2 {
		t.Error("wrong")
	}
}

func TestGrow(t *testing.T) {
	if len(Grow(2)) != 2 {
		t.Error("wrong")
	}
}

func TestCached(t *testing.T) {
	if Cached(1) != 7 {
		t.Error("wrong")
	}
}

func TestCachedAgain(t *testing.T) {
	if Cached(1) != 7 {
		t.Error("wrong")
	}
}

func TestRaise(t *testing.T) {
	if Raise(1) != 5 {
		t.Error("wrong")
	}
}

func TestSize(t *testing.T) {
	if Size() != 5 {
		t.Error("wrong")
	}
}

// A test that fails without any mutant says nothing about them.
func TestFailing(t *testing.T) {
	Unchecked(1, 2)
	t.Error("always")
}

func TestExiting(t *testing.T) {
	Unchecked(1, 2)
	os.Exit(0)
}

func TestSame(t *testing.T) {
	if FromOutside(2, 1) {
		t.Error("wrong")
	}
}

func Testimony() {}

func TestMain(m *testing.M) { os.Exit(m.Run()) }
