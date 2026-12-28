package tests_test

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

const twoLocals = "package p\n\nfunc F() (int, int) {\n\ta := func(x int) int { return x }; b := func(x int) int { return x + x }\n\treturn a(1), b(2)\n}\n"

func TestRenameSymbol_RenamesTheLocalOfTheLine(t *testing.T) {
	src := "package p\n\nimport \"strings\"\n\nvar x = 1\n\nfunc F(x string) string {\n\treturn strings.ToUpper(x)\n}\n"

	cases := []struct {
		name, source string
		args         map[string]any
		want         []string
	}{
		{"a line with two uses", src, map[string]any{"symbol": "x", "line": 8}, []string{"func F(y string) string", "strings.ToUpper(y)", "var x = 1"}},
		{"an import", src, map[string]any{"symbol": "strings", "line": 3}, []string{"y \"strings\"", "return y.ToUpper(x)"}},
		{"the column decides", twoLocals, map[string]any{"symbol": "x", "line": 4, "column": 47}, []string{"a := func(x int) int { return x }", "b := func(y int) int { return y + y }"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeInlineWorkspace(t, map[string]string{"p/p.go": tc.source})

			sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
			defer sess.Close()

			tc.args["new_name"] = "y"
			tc.args["file"] = "p/p.go"

			res := renameSymbol(t, sess, tc.args)
			if res.IsError {
				t.Fatalf("rename failed: %s", errText(res))
			}

			got := fileText(t, dir, "p/p.go")
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q in:\n%s", want, got)
				}
			}

			goVet(t, dir)
		})
	}
}

func TestRenameSymbol_RefusesALocalItCannotRename(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{"p/p.go": twoLocals})

	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	defer sess.Close()

	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"two locals on the line", map[string]any{"line": 4}, "2 locals named x on " + dir + "/p/p.go:4, at columns 12, 47; give column"},
		{"no local of that name", map[string]any{"symbol": "F", "line": 3}, "no local named F"},
		{"column elsewhere", map[string]any{"line": 4, "column": 2}, "no local named x"},
		{"no such line", map[string]any{"line": 40}, "has no line 40"},
		{"file without line", map[string]any{}, "both file and line"},
		{"package with line", map[string]any{"line": 4, "package": "p"}, "package does not go with"},
		{"shadowed", map[string]any{"symbol": "b", "line": 5, "new_name": "a"}, "already declared"},
		{"no such file", map[string]any{"file": "p/q.go", "line": 1}, "not a Go file"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"symbol": "x", "new_name": "y", "file": "p/p.go"}
			maps.Copy(args, tc.args)

			res := renameSymbol(t, sess, args)
			if !res.IsError || !strings.Contains(errText(res), tc.want) {
				t.Errorf("result = %q, want an error with %q", errText(res), tc.want)
			}

			assertFileUnchanged(t, dir, "p/p.go", twoLocals)
		})
	}
}
