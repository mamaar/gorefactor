package p

import (
	"testing"

	"example.com/unusedexport/support"
)

func TestOnly(t *testing.T) {
	OnlyTested()
	helper()
}

func helper() {
	support.Dial()

	var c support.Closer = support.Conn{}
	_ = c
}
