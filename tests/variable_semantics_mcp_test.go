package tests_test

import (
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

// variableCase runs a tool on a file holding decls and the body of F.
type variableCase struct {
	name  string
	decls string
	body  string
	args  map[string]any
	want  string // body of F afterwards
	err   string // or a part of the refusal
	goMod string // language version, 1.25 when empty
}

func variableSource(decls, body string) string {
	lines := strings.Split(body, "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = "\t" + l
		}
	}

	if decls != "" {
		decls += "\n\n"
	}

	return "package p\n\n" + decls + "func F(a, b int, s []int, t *T) any {\n" + strings.Join(lines, "\n") + "\n}\n\n" + variableDecls
}

const variableDecls = `type T struct {
	n int
	s []int
}

func (t *T) Inc() int { t.n++; return t.n }

func next(n *int) int { *n++; return *n }

func sink(v ...any) any { return v }

var global int
`

func runVariableCases(t *testing.T, tool string, cases []variableCase) {
	t.Helper()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			src := variableSource(tc.decls, tc.body)

			version := tc.goMod
			if version == "" {
				version = "1.25"
			}

			dir := writeInlineWorkspace(t, map[string]string{
				"go.mod": "module example.com/vars\n\ngo " + version + "\n",
				"p/p.go": src,
			})

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			args := map[string]any{"source_file": "p/p.go"}
			maps.Copy(args, tc.args)

			at, ok := args["at"].(string)
			if ok {
				before, _, _ := strings.Cut(src, at)
				line := 1 + strings.Count(before, "\n")

				delete(args, "at")

				if tool == "extract_variable" {
					args["start_line"], args["end_line"] = line, line
				} else {
					args["line"] = line
				}
			}

			res := callTool(t, sess, tool, args)
			got := readFile(t, filepath.Join(dir, "p", "p.go"))

			if tc.err != "" {
				if !res.IsError || !strings.Contains(errText(res), tc.err) {
					t.Errorf("result = %s, want a refusal containing %q", errText(res), tc.err)
				}

				if got != src {
					t.Errorf("a refusal changed the file:\n%s", got)
				}

				return
			}

			if res.IsError {
				t.Fatalf("refused: %s", errText(res))
			}

			want := variableSource(tc.decls, tc.want)
			if got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestInlineVariable_KeepsMeaning(t *testing.T) {
	x := map[string]any{"variable_name": "x"}

	runVariableCases(t, "inline_variable", []variableCase{
		{name: "parenthesizes by precedence", args: x,
			body: "x := a + b\nreturn sink(x*2, x, x+1, 1-x, -x)",
			want: "return sink((a+b)*2, a+b, a+b+1, 1-(a+b), -(a + b))"},
		{name: "negative operand", args: x, body: "x := -a\nreturn b - x", want: "return b - (-a)"},
		{name: "composite literal in a header", args: x,
			body: "x := T{n: 1}\nif x.n > a {\n\treturn 1\n}\nreturn 2",
			want: "if (T{n: 1}).n > a {\n\treturn 1\n}\nreturn 2"},
		{name: "same name elsewhere in the file is another variable", args: x,
			decls: "type U struct{ x int }\n\nfunc G(x int) U { return U{x: x} }",
			body:  "x := a + b\nreturn sink(x, U{x: 3}, G(1).x)",
			want:  "return sink(a+b, U{x: 3}, G(1).x)"},
		{name: "shadowing declaration is another variable", args: map[string]any{"variable_name": "x", "at": "x := a"},
			body: "x := a\nif b > 0 {\n\tx := b\n\tsink(x)\n}\nreturn x",
			want: "if b > 0 {\n\tx := b\n\tsink(x)\n}\nreturn a"},
		{name: "several declarations need a line", args: x,
			body: "x := a\nif b > 0 {\n\tx := b\n\tsink(x)\n}\nreturn x",
			err:  "declared on lines"},
		{name: "operand shadowed at the use", args: x,
			body: "x := a\nif b > 0 {\n\ta := b\n\treturn sink(x, a)\n}\nreturn x",
			err:  "a means something else"},
		{name: "reassigned", args: x, body: "x := 1\nif a > 0 {\n\tx = 2\n}\nreturn x", err: "x is written"},
		{name: "incremented", args: x, body: "x := 1\nx++\nreturn x", err: "x is written"},
		{name: "address taken", args: x, body: "x := 1\nreturn &x", err: "address"},
		{name: "pointer method", args: x, body: "x := T{}\nx.Inc()\nreturn x", err: "pointer method"},
		{name: "call used twice", args: x, body: "x := next(&a)\nreturn x + x", err: "used 2 times"},
		{name: "new slice used twice", args: x, body: "x := []int{1}\nx[0] = 2\nreturn x", err: "used 2 times"},
		{name: "new pointer used twice", args: x, body: "x := &T{}\nx.n = 2\nreturn x", err: "used 2 times"},
		{name: "new slice in a loop", args: x, body: "x := []int{0}\nfor range b {\n\tx[0]++\n}\nreturn nil", err: "loop"},
		{name: "call in the next statement", args: x, body: "x := next(&a)\nreturn sink(x)", want: "return sink(next(&a))"},
		{name: "call stored in a field", args: x, body: "x := next(&a)\nt.n = x\nreturn t", want: "t.n = next(&a)\nreturn t"},
		{name: "call in an if init", args: x,
			body: "if x := next(&a); x > 0 {\n\treturn 1\n}\nreturn 2",
			want: "if next(&a) > 0 {\n\treturn 1\n}\nreturn 2"},
		{name: "call past another statement", args: x, body: "x := next(&a)\nt.Inc()\nreturn x", err: "next statement"},
		{name: "call into a branch", args: x, body: "x := next(&a)\nif b > 0 {\n\treturn x\n}\nreturn nil", err: "not evaluated exactly once"},
		{name: "call into a short circuit", args: x, body: "x := next(&a)\nreturn b > 0 && x > 0", err: "not evaluated exactly once"},
		{name: "call into a closure", args: x, body: "x := next(&a)\nreturn func() int { return x }", err: "not evaluated exactly once"},
		{name: "call after another call", args: x, body: "x := next(&a)\nreturn sink(t.Inc(), x)", err: "t.Inc()"},
		{name: "call next to what it may change", args: x, body: "x := t.Inc()\nreturn sink(t.n, x)", err: "t.n"},
		{name: "operand assigned later", args: x, body: "x := a + 1\na = 5\nreturn sink(x, a)", err: "next statement"},
		{name: "pointer whose target is written", args: x, body: "x := t\nx.n = 1\nreturn x", want: "t.n = 1\nreturn t"},
		{name: "field changed later", args: x, body: "x := t.n\nt.Inc()\nreturn x", err: "next statement"},
		{name: "field next to a call", args: x, body: "x := t.n\nreturn sink(x, t.Inc())", err: "t.Inc()"},
		{name: "field in the next statement", args: x, body: "x := t.n\nt.n = x + 1\nreturn t", want: "t.n = t.n + 1\nreturn t"},
		{name: "package variable", args: x, body: "x := global\nglobal = 2\nreturn x", err: "next statement"},
		{name: "unchanged operands in a loop", args: x,
			body: "x := a * b\nfor range s {\n\tsink(x)\n}\nreturn nil",
			want: "for range s {\n\tsink(a * b)\n}\nreturn nil"},
		{name: "loop variable shared by iterations", args: x, goMod: "1.21",
			body: "for _, v := range s {\n\tx := v\n\tdefer func() { sink(x) }()\n}\nreturn nil",
			err:  "not evaluated exactly once"},
		{name: "loop variable of one iteration", args: x,
			body: "for _, v := range s {\n\tx := v\n\tdefer func() { sink(x) }()\n}\nreturn nil",
			want: "for _, v := range s {\n\tdefer func() { sink(v) }()\n}\nreturn nil"},
		{name: "copy of a variable with the same name", args: map[string]any{"variable_name": "a"},
			body: "for range s {\n\ta := a\n\tdefer func() { sink(a) }()\n}\nreturn nil",
			want: "for range s {\n\tdefer func() { sink(a) }()\n}\nreturn nil"},
		{name: "call next to a local variable it cannot reach", args: x,
			body: "x := t.Inc()\ns = append(s, x)\nreturn s", want: "s = append(s, t.Inc())\nreturn s"},
		{name: "call that yields the called method", args: x, decls: "func get(t *T) *T { t.n = 7; return t }\n\nfunc (t *T) Add(n int) int { return t.n + n }",
			body: "x := t.Inc()\nreturn get(t).Add(x)", err: "get(t)"},
		{name: "operand assigned in an if init", args: x,
			body: "x := a + 1\nif a = 5; x > 3 {\n\treturn a\n}\nreturn nil", err: "a = 5"},
		{name: "declared type differs", args: x, body: "var x int64 = 1\nreturn x", want: "return int64(1)"},
		{name: "declared type of a nil", args: x, body: "var x *T = nil\nreturn x", want: "return (*T)(nil)"},
		{name: "integer constant keeps its type", args: x, body: "x := 3\nreturn x * 1.0", want: "return int(3) * 1.0"},
		{name: "float constant arithmetic is exact", args: x, body: "x := 0.1\nreturn x + 0.2", err: "exactly"},
		{name: "converted constant arithmetic is exact", args: x, body: "x := 3\nreturn float64(x) * 0.1", err: "exactly"},
		{name: "constant overflow", args: x, body: "x := 300\nreturn uint8(x)", err: "would not compile"},
		{name: "one name of a multiple declaration", args: x, body: "x, y := a, b\nreturn sink(x, y)", err: "together with"},
		{name: "several results", args: x, decls: "func two() (int, int) { return 1, 2 }", body: "x, y := two()\nreturn sink(x, y)", err: "together with"},
		{name: "one of a var group", args: x,
			body: "var (\n\tx = a\n\ty = b\n)\nreturn sink(x, y)",
			want: "var (\n\ty = b\n)\nreturn sink(a, y)"},
		{name: "no value", args: x, body: "var x int\nreturn x", err: "no value"},
		{name: "parameter", args: map[string]any{"variable_name": "a"}, body: "return a", err: "no local variable a"},
		{name: "package level", args: map[string]any{"variable_name": "global"}, body: "return global", err: "package level"},
		{name: "not declared", args: x, body: "return a", err: "no local variable x"},
	})
}

func TestExtractVariable_KeepsMeaning(t *testing.T) {
	v := func(at, expr string) map[string]any {
		return map[string]any{"variable_name": "v", "at": at, "expression": expr}
	}

	runVariableCases(t, "extract_variable", []variableCase{
		{name: "identifier inside another", args: v("return", "b"), decls: "var ab int",
			body: "return ab + b", want: "v := b\nreturn ab + v"},
		{name: "not a whole expression", args: v("return", "b + 1"), body: "return a * b + 1", err: "not an expression"},
		{name: "not on the line", args: v("return", "nope"), body: "return a", err: "not an expression"},
		{name: "unchanged operands in an else if", args: v("else if", "a*2"),
			body: "if b > 0 {\n\treturn 0\n} else if a*2 > 3 {\n\treturn 1\n}\nreturn 2",
			want: "v := a * 2\nif b > 0 {\n\treturn 0\n} else if v > 3 {\n\treturn 1\n}\nreturn 2"},
		{name: "index in an else if", args: v("else if", "s[0]"),
			body: "if len(s) == 0 {\n\treturn 0\n} else if s[0] > 3 {\n\treturn 1\n}\nreturn 2",
			err:  "not evaluated exactly once"},
		{name: "index after a guard", args: v("return", "s[0]"), body: "return len(s) > 0 && s[0] > 1", err: "not evaluated exactly once"},
		{name: "call in a loop condition", args: v("for", "next(&a)"), body: "for next(&a) < 3 {\n}\nreturn a", err: "not evaluated exactly once"},
		{name: "call in an if condition", args: v("if", "next(&a)"),
			body: "if next(&a) > 3 {\n\treturn 1\n}\nreturn a",
			want: "v := next(&a)\nif v > 3 {\n\treturn 1\n}\nreturn a"},
		{name: "call after another call", args: v("return", "next(&a)"), body: "return sink(t.Inc(), next(&a))", err: "t.Inc()"},
		{name: "call next to a local variable it cannot reach", args: v("s = append", "t.Inc()"),
			body: "s = append(s, t.Inc())\nreturn s", want: "v := t.Inc()\ns = append(s, v)\nreturn s"},
		{name: "call before another call", args: v("return", "next(&t.n)"),
			body: "return sink(next(&t.n), t.Inc())", want: "v := next(&t.n)\nreturn sink(v, t.Inc())"},
		{name: "operand assigned in an if init", args: v("if", "a*2"),
			body: "if a = 5; a*2 > 3 {\n\treturn a\n}\nreturn nil", err: "a = 5"},
		{name: "on the second line of a statement", args: v("\t\ta*b", "a*b"),
			body: "return sink(\n\ta*b,\n)", want: "v := a * b\nreturn sink(\n\tv,\n)"},
		{name: "statement sharing its line", args: v("return nil", "a*b"),
			body: "f := func() any { return nil }; sink(f, a*b)\nreturn f",
			want: "f := func() any { return nil }\nv := a * b\nsink(f, v)\nreturn f"},
		{name: "in a case body", args: v("return a*b", "a*b"),
			body: "switch {\ncase a > b:\n\treturn a*b\n}\nreturn nil",
			want: "switch {\ncase a > b:\n\tv := a * b\n\treturn v\n}\nreturn nil"},
		{name: "name declared in the if header", args: v("if", "n*2"),
			body: "if n := a; n*2 > 3 {\n\treturn 1\n}\nreturn 2", err: "n is not declared"},
		{name: "assigned operand", args: v("t.n", "t.n"), body: "t.n = 4\nreturn t", err: "is written"},
		{name: "address", args: v("return", "t.n"), body: "return &t.n", err: "address"},
		{name: "name in use", args: map[string]any{"variable_name": "global", "at": "sink(a*b", "expression": "a*b"},
			body: "sink(a*b)\nreturn global", err: "global is already declared"},
		{name: "constant that would change type", args: v("return", "2"), decls: "var rate float64", body: "return rate * 2", err: "would have type int"},
		{name: "integer part of a float constant", args: v("return", "1"), body: "return 1 / 2.0", err: "exactly"},
		{name: "float constant arithmetic is exact", args: v("return", "0.1"), body: "return 0.1 + 0.2", err: "exactly"},
		{name: "part of an integer constant", args: v("return", "60*60"), body: "return 60*60 * 24", want: "v := 60 * 60\nreturn v * 24"},
		{name: "several values", args: v("return add(two", "two()"), decls: "func two() (int, int) { return 1, 2 }\n\nfunc add(a, b int) int { return a + b }",
			body: "return add(two())", err: "single value"},
		{name: "outside a function", args: v("var limit", "2*3"), decls: "var limit = 2*3", body: "return a", err: "not inside a function"},
	})
}
