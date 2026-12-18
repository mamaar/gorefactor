package use

import "testing"

func TestUse(t *testing.T) {
	if !Use(1, 1) {
		t.Error("wrong")
	}
}
