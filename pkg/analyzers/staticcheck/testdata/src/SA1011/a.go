package a

import "strings"

const invalid = "\xff"

func f(s string) {
	strings.ContainsAny(s, "\x80")   // want `not a valid UTF-8 encoded string`
	strings.IndexAny(s, invalid)     // want `not a valid UTF-8 encoded string`
	strings.LastIndexAny(s, "a\xff") // want `not a valid UTF-8 encoded string`
	strings.Trim(s, "\xff")          // want `not a valid UTF-8 encoded string`
	strings.TrimLeft(s, "\xff")      // want `not a valid UTF-8 encoded string`
	strings.TrimRight(s, "\xff")     // want `not a valid UTF-8 encoded string`
	strings.ContainsAny(s, "é")
	strings.Index(s, "\xff")
	strings.ContainsAny("\xff", s)
}
