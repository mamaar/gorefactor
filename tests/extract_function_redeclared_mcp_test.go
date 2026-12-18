package tests_test

import (
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestExtractFunction_DeclaresARedeclaredVariableOnlyWhenTheBodyDoesNot(t *testing.T) {
	const prelude = "package p\n\nimport \"errors\"\n\ntype myErr struct{}\n\nfunc (*myErr) Error() string { return \"\" }\n\n" +
		"func check() error { return nil }\n\nfunc parse(string) (int, error) { return 0, nil }\n\nfunc typed() (int, *myErr) { return 0, nil }\n\n" +
		"func note(error) {}\n\nvar _ = errors.New\n\n"

	for _, tc := range []struct {
		name, body string // the block to extract is between the two marker comments
		want       string // the declaration the new function must hold, or "" for none
	}{
		{
			name: "guard after a define",
			body: "func Use() {\n\terr := check()\n\tnote(err)\n\t// from\n\tn, err := parse(\"1\")\n\tif err != nil {\n\t\treturn\n\t}\n\tm := n * 2\n\t// to\n\tprintln(m)\n}",
		},
		{
			name: "value used after the block",
			body: "func Use() {\n\terr := check()\n\tnote(err)\n\t// from\n\tn, err := parse(\"1\")\n\tn++\n\t// to\n\tprintln(n, err)\n}",
		},
		{
			name: "one value per variable",
			body: "func Use() {\n\terr := check()\n\tnote(err)\n\t// from\n\tn, err := 1, check()\n\tnote(err)\n\tn++\n\t// to\n\tprintln(n)\n}",
		},
		{
			name: "define in a nested scope leaves the outer one",
			body: "func Use() {\n\terr := check()\n\tnote(err)\n\t// from\n\tn := 1\n\tif n > 0 {\n\t\terr = check()\n\t\tnote(err)\n\t}\n\t// to\n}",
			want: "var err error",
		},
		{
			name: "plain assignment before the define",
			body: "func Use() {\n\terr := check()\n\tnote(err)\n\t// from\n\terr = check()\n\tnote(err)\n\tn, err := parse(\"1\")\n\tprintln(n, err)\n\t// to\n}",
			want: "var err error",
		},
		{
			name: "define would infer another type",
			body: "func Use() {\n\terr := check()\n\tnote(err)\n\t// from\n\tn, err := typed()\n\tif err != nil {\n\t\terr = errors.New(\"x\")\n\t}\n\tnote(err)\n\tn++\n\t// to\n}",
			want: "var err error",
		},
		{
			name: "constant would infer another type",
			body: "func Use() {\n\tvar size int64 = 4\n\tprintln(size)\n\t// from\n\tn, size := 1, 2\n\tprintln(n, size)\n\t// to\n}",
			want: "var size int64",
		},
		{
			name: "comma-ok into a named bool",
			body: "type flag bool\n\nfunc Use(m map[string]int, f flag) {\n\tok := f\n\tprintln(ok)\n\t// from\n\tn, ok := m[\"a\"]\n\tok = ok && f\n\tprintln(n, ok)\n\t// to\n}",
			want: "var ok flag",
		},
		{
			name: "right-hand side reads the zero value",
			body: "func wrap(err error) (int, error) { return 0, err }\n\nfunc Use() {\n\tvar err error\n\t// from\n\tn, err := wrap(err)\n\tprintln(n, err)\n\t// to\n}",
			want: "var err error",
		},
		{
			name: "early return before the define returns the variable",
			body: "func Use(s string) error {\n\tn := 0\n\tprintln(n)\n\t// from\n\tif s == \"\" {\n\t\treturn errors.New(\"empty\")\n\t}\n\tm, n := len(s), len(s)\n\tprintln(m)\n\t// to\n\tprintln(n)\n\treturn nil\n}",
			want: "var n int",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := prelude + tc.body + "\n"
			dir := writeInlineWorkspace(t, map[string]string{"p/p.go": src})
			goVets(t, dir, "")

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			lineOf := func(mark string) int {
				before, _, _ := strings.Cut(src, mark)
				return strings.Count(before, "\n") + 1
			}

			callJSON(t, sess, "extract_function", map[string]any{
				"source_file": "p/p.go", "start_line": lineOf("// from") + 1, "end_line": lineOf("// to") - 1, "new_function_name": "extracted",
			})

			got := fileText(t, dir, "p/p.go")
			_, decl, _ := strings.Cut(got, "\nfunc extracted(")
			decl, _, _ = strings.Cut(decl, "\n}\n")

			if tc.want == "" && strings.Contains(decl, "\tvar ") || !strings.Contains(decl, tc.want) {
				t.Errorf("want declaration %q in:\n%s", tc.want, got)
			}

			goVets(t, dir, "")
		})
	}
}
