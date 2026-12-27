package a

import "strings"

func f(s string) {
	strings.TrimLeft(s, "42133") // want `cutset contains duplicate characters`
	strings.TrimRight(s, "  ")   // want `cutset contains duplicate characters`
	strings.TrimLeft(s, "abc")
	strings.Trim(s, "\"\"") // want `cutset contains duplicate characters`
	strings.TrimPrefix(s, "aa")
}
