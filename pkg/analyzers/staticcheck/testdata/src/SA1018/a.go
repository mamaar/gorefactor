package a

import (
	"bytes"
	"strings"
)

func f(s string, b []byte, n int) {
	_ = strings.Replace(s, "a", "b", 0) // want `n == 0`
	_ = bytes.Replace(b, b, b, 0)       // want `n == 0`
	_ = strings.Replace(s, "a", "b", -1)
	_ = strings.Replace(s, "a", "b", n)
}
