package lsp

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const extractFunctionKind = "refactor.extract.function"

func TestServe_ExtractingTakesTheStatementsTheSelectionTouches(t *testing.T) {
	cases := []struct {
		name, src string
		want      string // the body of the new function
	}{
		{
			"ends of two statements",
			"func f() {\n\tprint«ln(1)\n\tprintln(2)\n\tprint»ln(3)\n\tprintln(4)\n}\n",
			"println(1)\n\tprintln(2)\n\tprintln(3)\n}",
		},
		{
			"part of one statement in a block",
			"func f() {\n\tfor {\n\t\tprintln(1)\n\t\tprint«ln»(2)\n\t}\n}\n",
			"func extracted() {\n\tprintln(2)\n}",
		},
		{
			"out of a block",
			"func f(n int) {\n\tif n > 0 {\n\t\tprintln(«1)\n\t}\n\tprint»ln(2)\n\tprintln(3)\n}\n",
			"if n > 0 {\n\t\tprintln(1)\n\t}\n\tprintln(2)\n}",
		},
		{
			"from one case into the next",
			"func f(n int) {\n\tswitch n {\n\tcase 1:\n\t\tprintln(«1)\n\tcase 2:\n\t\tprint»ln(2)\n\t}\n}\n",
			"func extracted(n int) {\n\tswitch n {",
		},
		{
			"within a case",
			"func f(n int) {\n\tswitch n {\n\tcase 1:\n\t\tprint«ln»(1)\n\t}\n}\n",
			"func extracted() {\n\tprintln(1)\n}",
		},
		{
			"into the comment after the last statement of a case",
			"func f(n int) {\n\tswitch n {\n\tcase 1:\n\t\tprint«ln(1)\n\t\tprintln(2) // why» now\n\tcase 2:\n\t}\n}\n",
			"func extracted() {\n\tprintln(1)\n\tprintln(2)",
		},
		{
			"into a comment line before the next case",
			"func f(n int) {\n\tswitch n {\n\tcase 1:\n\t\t«println(1)\n\t\t// more» to come\n\tdefault:\n\t}\n}\n",
			"func extracted() {\n\tprintln(1)",
		},
		{
			"into the comment at the end of the last case",
			"func f(c chan int) {\n\tselect {\n\tcase <-c:\n\t\t«println(1) // do»ne\n\t}\n}\n",
			"func extracted() {\n\tprintln(1)",
		},
		{
			"from the comment at the end of the statement before",
			"func f() {\n\tprintln(1) // o«ne\n\tprint»ln(2)\n}\n",
			"func extracted() {\n\tprintln(2)\n}",
		},
		{
			"a whole expression",
			"func f(a, b int) {\n\tprintln(«a*b»)\n}\n",
			"func extracted(a int, b int) {\n\tprintln(a * b)\n}",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text, within := markedSelection(t, "package a\n\n"+tc.src)
			root := writeTree(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text})
			c := refactorClient(t, root, true)

			actions := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within, extractFunctionKind)
			if len(actions) != 1 {
				t.Fatalf("offered %v", kinds(actions))
			}

			a := result[codeAction](t, c.ask(t, "codeAction/resolve", actions[0]))

			got := refactored(t, a, root, map[string]string{"a.go": text})["a.go"]
			if !strings.Contains(got, tc.want) {
				t.Errorf("no %q in\n%s", tc.want, got)
			}
		})
	}
}

func TestServe_AWholeExpressionMayBecomeAVariableOrAFunction(t *testing.T) {
	text, within := markedSelection(t, "package a\n\ntype T struct{}\n\nfunc (t T) f(a, b int) {\n\tprintln(«a*b»)\n}\n")
	root := writeFiles(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text})
	c := refactorClient(t, root, true)

	got := kinds(refactorActionsAt(t, c, filepath.Join(root, "a.go"), within, "refactor.extract"))
	for _, want := range []string{extractFunctionKind, "refactor.extract.method", "refactor.extract.variable"} {
		if !slices.Contains(got, want) {
			t.Errorf("no %s in %v", want, got)
		}
	}
}

func TestServe_ExtractingAFunctionSaysWhyItCannot(t *testing.T) {
	const unselected = "select the statements to extract"

	cases := []struct {
		name, src string
		reason    string // empty: not listed at all
	}{
		{"a cursor", "func f() {\n\tprint|ln(1)\n}\n", unselected},
		{"a comment", "func f() {\n\t«// above»\n\tprintln(1)\n}\n", unselected},
		{"a statement beside another", "func f() {\n\t«println(1)»; println(2)\n}\n", "share a line"},
		{"a block on one line", "func f(b bool) {\n\tif b { «println(1)» }\n}\n", "share a line"},
		{"a function literal of the package", "var f = func() {\n\t«println(1)»\n}\n", "declared function"},
		{"a cursor outside a function", "var v| = 1\n", ""},
		{"a whole function", "«func f() {\n}»\n", ""},
		{"a cursor after a function", "func f() {\n}|\n", ""},
	}

	for _, tc := range cases {
		for _, supports := range []bool{true, false} {
			for _, resolves := range []bool{true, false} {
				t.Run(tc.name, func(t *testing.T) {
					text, within := markedSelection(t, "package a\n\n"+tc.src)
					root := writeFiles(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text})
					c := disabledClient(t, root, resolves, supports)

					actions := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within, extractFunctionKind)

					if !supports || tc.reason == "" {
						if len(actions) != 0 {
							t.Fatalf("offered %v", kinds(actions))
						}

						return
					}

					if len(actions) != 1 || actions[0].Disabled == nil {
						t.Fatalf("offered %+v", actions)
					}

					a := actions[0]
					if !strings.Contains(a.Disabled.Reason, tc.reason) || a.Edit != nil || a.Data != nil {
						t.Errorf("%+v, reason %q", a, a.Disabled.Reason)
					}
				})
			}
		}
	}
}
