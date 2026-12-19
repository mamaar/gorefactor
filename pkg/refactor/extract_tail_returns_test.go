package refactor

import (
	"path/filepath"
	"testing"

	"github.com/mamaar/gorefactor/pkg/types"
)

func TestExtractFunctionTailReturnsWithoutResults(t *testing.T) {
	cases := []struct{ name, src string }{
		{
			name: "every path returns",
			src: `package main

func run(n int) {
	if n == 0 { // start
		println("zero")
		return
	} else {
		println("other")
		return
	} // end
}
`,
		},
		{
			name: "code after the enclosing block stays unreached",
			src: `package main

func run(n int) {
	if n > 10 {
		println(n) // start
		return     // end
	}
	println("small")
}
`,
		},
		{
			name: "a path ends in os.Exit",
			src: `package main

import sys "os"

func run(n int) {
	if n == 0 { // start
		return
	} else {
		sys.Exit(1)
	} // end
}
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			extractAndVet(t, tc.src, "func measure(n int) {", "measure(n)\nreturn")
		})
	}
}

func TestExtractMethodTailReturnsWithoutResults(t *testing.T) {
	src := `package main

type counter struct{ n int }

func (c *counter) run() {
	if c.n > 10 {
		c.n = 0 // start
		return  // end
	}
	c.n++
}
`
	eng, ws := writeExtractWorkspace(t, map[string]string{"main.go": src})
	startLine, endLine := extractLines(t, src, "// start", "// end")

	plan, err := eng.ExtractMethod(ws, types.ExtractMethodRequest{
		SourceFile:    filepath.Join(ws.RootPath, "main.go"),
		StartLine:     startLine,
		EndLine:       endLine,
		NewMethodName: "reset",
		TargetStruct:  "counter",
	})
	if err != nil {
		t.Fatalf("ExtractMethod: %v", err)
	}

	call := callOf(t, plan)
	if call != "c.reset()\nreturn" {
		t.Errorf("call site = %q, want %q", call, "c.reset()\nreturn")
	}

	vetPlan(t, ws, plan)
}

// A name that only looks like a call that never returns must not count as one.
func TestExtractFunctionShadowedTerminalCallFallsThrough(t *testing.T) {
	const logger = `package main

type logger struct{ lines []string }

func (l *logger) Fatal(s string) { l.lines = append(l.lines, s) }

`

	t.Run("early return", func(t *testing.T) {
		extractAndVet(t, logger+`func run(n int) {
	log := &logger{}
	if n == 0 { // start
		return
	} else {
		log.Fatal("x")
	} // end
	println("after", len(log.lines))
}
`, "func measure(n int, log *logger) bool {", "if !measure(n, log) {\n\treturn\n}")
	})

	t.Run("variable assigned on one path keeps its value on the other", func(t *testing.T) {
		extractAndVet(t, logger+`func run(n int) int {
	log := &logger{}
	x := 5
	if n == 0 { // start
		x = 1
	} else {
		log.Fatal("x")
	} // end
	return x
}
`, "func measure(n int, x int, log *logger) int {", "x = measure(n, x, log)")
	})

	t.Run("panic", func(t *testing.T) {
		extractAndVet(t, `package main

func run(n int) int {
	panic := func(s string) { println(s) }
	x := 5
	if n == 0 { // start
		x = 1
	} else {
		panic("x")
	} // end
	return x
}
`, "func measure(n int, x int, panic func(s string)) int {", "x = measure(n, x, panic)")
	})
}
