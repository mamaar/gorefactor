package a

const name = "n"

const joined = "a" + "b" // want `adjacent string literals: write "ab"`

func chains(x string) []string {
	return []string{
		"a" + "b" + x,       // want `write "ab"`
		x + "a" + "b",       // want `write "ab"`
		x + "a"+"b" + "c",   // want `write "abc"`
		"a" + "b" + x + "c" + "d", // want `write "ab"` `write "cd"`
		x + ("a" + "b") + x, // want `write "ab"`
		id("a" + "b") + "c" + "d", // want `write "ab"` `write "cd"`
		"a" + name + "b",
		"a" + x + "b",
	}
}

func spelling() []string {
	return []string{
		"\x41\n" + "\u00e9\"", // want `write "\\x41\\n\\u00e9\\""`
		`\d` + `"x"`,          // want "write `.d\"x\"`"
		`\d` + "x",            // want "write `.dx`"
		`\d"` + "\n",          // want `write "\\\\d\\"\\n"`
		`\d` + "`",            // want "write \"..d`\""
		"\xe2" + "\x82\xac",   // want `write "\\xe2\\x82\\xac"`
	}
}

func deliberate() []string {
	return []string{
		"a" +
			"b",
		"a" + "b" + // want `write "ab"`
			"c",
		`a
b` + "c",
		"a" + /* why */ "b",
		"a" + "b", //nolint:adjacentliterals // kept apart
	}
}

func id(s string) string { return s }

var sum = 1 + 2
