package tests_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

const ambiguousSource = `package p

type Runner interface{ Walk() }

type A struct{}

func (A) Run()  {}
func (A) Walk() {}
func (A) Both() {}

type B struct{}

func (B) Run()  {}
func (B) Only() {}

func Both() {}

func use() { A{}.Run(); B{}.Run(); A{}.Both(); Both(); B{}.Only(); A{}.Walk() }
`

// ambiguousTools are the tools that take a bare function name, with the rest of their arguments.
var ambiguousTools = map[string]struct {
	tool, nameArg string
	args          map[string]any
}{
	"analyze_symbol": {"analyze_symbol", "symbol", map[string]any{"package": "p"}},
	"change_signature": {"change_signature", "function_name", map[string]any{
		"source_file": "p/p.go", "subcommand": "add_param", "params": []map[string]any{{"name": "n", "type": "int"}}, "default_value": "0", "dry_run": true,
	}},
	"add_context_parameter":          {"add_context_parameter", "function_name", map[string]any{"source_file": "p/p.go", "dry_run": true}},
	"add_context_parameter threaded": {"add_context_parameter", "function_name", map[string]any{"source_file": "p/p.go", "thread": true, "dry_run": true}},
}

func TestBareMethodName(t *testing.T) {
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, map[string]string{
		"p/p.go":      ambiguousSource,
		"p/p_test.go": "package p_test\n\ntype B struct{}\n\nfunc (B) Only() {}\n",
	}))
	defer sess.Close()

	for name, tt := range ambiguousTools {
		t.Run(name, func(t *testing.T) {
			call := func(symbol string) (bool, string) {
				args := maps.Clone(tt.args)
				args[tt.nameArg] = symbol
				res, text := sdCall(t, sess, tt.tool, args)

				return res.IsError, text
			}

			for symbol, want := range map[string]string{"Run": "A.Run, B.Run", "Walk": "A.Walk, Runner.Walk"} {
				failed, text := call(symbol)
				if !failed || !strings.Contains(text, "ambiguous") || !strings.Contains(text, want) {
					t.Errorf("%s: want a refusal listing %s, got %s", symbol, want, text)
				}
			}

			for _, symbol := range []string{"Only", "A.Run", "Both"} {
				failed, text := call(symbol)
				if failed {
					t.Errorf("%s: %s", symbol, text)
				}
			}
		})
	}
}

func TestAddContextParameter_FunctionWinsOverAMethodOfItsName(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{"p/p.go": "package p\n\ntype A struct{}\n\nfunc (A) Run(n int) {}\n\nfunc Run(s string) {}\n"})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	callJSON(t, sess, "add_context_parameter", map[string]any{"function_name": "Run", "source_file": "p/p.go"})

	got := readRel(t, dir, "p/p.go")
	if !strings.Contains(got, "func Run(ctx context.Context, s string) {}") || !strings.Contains(got, "func (A) Run(n int) {}") {
		t.Errorf("p.go =\n%s", got)
	}
}
