package a

import (
	"io"
	"regexp"
)

const open = "(" + "x"

func f(s string, b []byte, r io.RuneReader) {
	regexp.MustCompile("x(")        // want `error parsing regexp`
	regexp.Compile(open)            // want `error parsing regexp`
	regexp.Match("[", b)            // want `error parsing regexp`
	regexp.MatchString("*", s)      // want `error parsing regexp`
	regexp.MatchReader("a{2,1}", r) // want `error parsing regexp`
	regexp.CompilePOSIX(`\d`)       // want `error parsing regexp`
	regexp.MustCompilePOSIX(`x(`)   // want `error parsing regexp`
	regexp.MustCompile(`\d+`)
	regexp.MustCompile(s)
	regexp.QuoteMeta("(")
}
