package a

import . "strings"

func dot(s string) {
	Repeat(s, 2) // want `Repeat doesn't have side effects`
}
