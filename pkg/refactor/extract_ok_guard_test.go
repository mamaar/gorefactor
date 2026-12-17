package refactor

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/pkg/types"
)

// TestExtractFunctionOkGuard: a block that returns early on some paths and
// falls through on others, in a function or closure with no results, becomes
// a function returning its outputs plus a bool that is false when it returned.
func TestExtractFunctionOkGuard(t *testing.T) {
	cases := []struct{ name, src, wantSig, wantCall string }{
		{
			name: "handler with an output used after the block",
			src: `package main

import "net/http"

func serve(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q") // start
	if q == "" {
		http.Error(w, "missing q", 400)
		return
	} // end
	w.Write([]byte(q))
}
`,
			wantSig:  "func measure(r *http.Request, w http.ResponseWriter) (string, bool) {",
			wantCall: "q, ok := measure(r, w)\nif !ok {\n\treturn\n}",
		},
		{
			name: "two early returns and no outputs",
			src: `package main

func run(n int) {
	if n < 0 { // start
		return
	}
	if n > 100 {
		return
	} // end
	println(n)
}
`,
			wantSig:  "func measure(n int) bool {",
			wantCall: "if !measure(n) {\n\treturn\n}",
		},
		{
			name: "ok is taken",
			src: `package main

func run(n int) {
	ok := n > 0
	m := n * 2 // start
	if !ok {
		return
	} // end
	println(m, ok)
}
`,
			wantSig:  "func measure(n int, ok bool) (int, bool) {",
			wantCall: "m, ok2 := measure(n, ok)\nif !ok2 {\n\treturn\n}",
		},
		{
			name: "block inside a closure without results",
			src: `package main

func run(items []int) {
	each := func(n int) {
		m := n * 2 // start
		if m > 10 {
			return
		} // end
		println(m)
	}
	each(items[0])
}
`,
			wantSig:  "func measure(n int) (int, bool) {",
			wantCall: "m, ok := measure(n)\nif !ok {\n\treturn\n}",
		},
		{
			name: "return inside a nested closure is not an early return",
			src: `package main

func run(n int) {
	if n < 0 { // start
		return
	}
	f := func() int {
		return 1
	} // end
	println(f())
}
`,
			wantSig:  "func measure(n int) (func() int, bool) {",
			wantCall: "f, ok := measure(n)\nif !ok {\n\treturn\n}",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := extractAndVet(t, tc.src, tc.wantSig, tc.wantCall)

			decl := declOf(t, plan)
			if !strings.Contains(decl, "false") || !strings.Contains(decl, "true") {
				t.Errorf("want early returns ending in false and a final true in:\n%s", decl)
			}
		})
	}
}

func TestExtractMethodOkGuard(t *testing.T) {
	src := `package main

import "net/http"

type Handler struct{}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q") // start
	if q == "" {
		http.Error(w, "missing q", 400)
		return
	} // end
	w.Write([]byte(q))
}
`
	eng, ws := writeExtractWorkspace(t, map[string]string{"main.go": src})
	startLine, endLine := extractLines(t, src, "// start", "// end")

	plan, err := eng.ExtractMethod(ws, types.ExtractMethodRequest{
		SourceFile:    filepath.Join(ws.RootPath, "main.go"),
		StartLine:     startLine,
		EndLine:       endLine,
		NewMethodName: "parseQ",
		TargetStruct:  "Handler",
	})
	if err != nil {
		t.Fatalf("ExtractMethod: %v", err)
	}

	if !strings.Contains(declOf(t, plan), "func (h *Handler) parseQ(r *http.Request, w http.ResponseWriter) (string, bool) {") {
		t.Errorf("unexpected declaration:\n%s", declOf(t, plan))
	}

	wantCall := "q, ok := h.parseQ(r, w)\nif !ok {\n\treturn\n}"
	if got := callOf(t, plan); got != wantCall {
		t.Errorf("call site = %q, want %q", got, wantCall)
	}

	vetPlan(t, ws, plan)
}

// TestExtractFunctionOkGuardKeepsRefusals: only functions without results get
// the bool guard; a result that is not error keeps the refusal, bare returns
// of named results included.
func TestExtractFunctionOkGuardKeepsRefusals(t *testing.T) {
	cases := []struct{ name, src string }{
		{"unnamed result", `package main

func f(n int) int {
	if n < 0 { // start
		return 0
	} // end
	return n
}
`},
		{"named result with bare return", `package main

func f(n int) (out int) {
	if n < 0 { // start
		return
	} // end
	return n
}
`},
		{"closure with a result", `package main

func f() {
	g := func(n int) int {
		if n < 0 { // start
			return 0
		} // end
		return n
	}
	g(1)
}
`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng, ws := writeExtractWorkspace(t, map[string]string{"main.go": tc.src})
			startLine, endLine := extractLines(t, tc.src, "// start", "// end")

			_, err := eng.ExtractFunction(ws, types.ExtractFunctionRequest{
				SourceFile:      filepath.Join(ws.RootPath, "main.go"),
				StartLine:       startLine,
				EndLine:         endLine,
				NewFunctionName: "measure",
			})
			if err == nil {
				t.Fatal("want a refusal")
			}
		})
	}
}
