package a

type name string

func f(s string, n name, bs []byte) {
	for _, r := range []rune(s) { // want `should range over string, not \[\]rune\(string\)`
		_ = r
	}

	var r rune
	for _, r = range []rune(n) { // want `should range over string`
		_ = r
	}

	x := []rune(string(bs))
	for _, r := range x { // want `should range over string`
		_ = r
	}

	kept := []rune(s)
	for _, r := range kept {
		_ = r
	}

	_ = len(kept)

	for i, r := range []rune(s) {
		_, _ = i, r
	}

	for range []rune(s) {
	}

	for _, r := range []int32{1} {
		_ = r
	}
}
