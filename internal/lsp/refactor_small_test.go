package lsp

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	variableAllKind = "refactor.extract.variableAll"
	constantOneKind = "refactor.extract.constantOne"
	dotImportKind   = "refactor.rewrite.eliminateDotImport"
)

const smallDecls = "package a\n\ntype T struct{ x, y int }\n\nfunc g() int { return 1 }\n\n"

// offeredSmall offers the actions of kind at the mark in a.go, which follows head.
func offeredSmall(t *testing.T, kind, head, src string) (*client, []codeAction, string, map[string]string) {
	t.Helper()

	text, within := markedSelection(t, head+src)
	files := map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text}
	root := writeFiles(t, files)
	c := refactorClient(t, root, true)

	return c, refactorActionsAt(t, c, filepath.Join(root, "a.go"), within, kind), root, files
}

func TestServe_ExtractingEveryOccurrenceIntoAVariable(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{
			"two in a row",
			"func f(a, b int) {\n\tprintln(«a + b»)\n\tprintln(a+b, (a+b)*2)\n}\n",
			"value := a + b\n\tprintln(value)\n\tprintln(value, (value)*2)",
		},
		{
			"before the block that holds them all",
			"func f(a, b int) {\n\tif a > 0 {\n\t\tprintln(a * b)\n\t}\n\n\tprintln(«a * b»)\n}\n",
			"value := a * b\n\tif a > 0 {\n\t\tprintln(value)",
		},
		{
			"not where a name means something else",
			"func f(a int) {\n\tprintln(«a+1»)\n\t{\n\t\ta := \"\"\n\t\tprintln(a + \"1\")\n\t}\n\t{\n\t\ta := 2\n\t\tprintln(a+1)\n\t}\n\tprintln(a+1)\n}\n",
			"println(a+1)\n\t}\n\tprintln(value)",
		},
		{
			"into a function literal",
			"func f(a int) {\n\th := func() { println(a * 3) }\n\th()\n\tprintln(«a * 3»)\n}\n",
			"value := a * 3\n\th := func() { println(value) }",
		},
		{
			"a field through a pointer that is read at once",
			"func f(p *T) {\n\tprintln(«p.x»)\n\tprintln(p.x)\n}\n",
			"value := p.x\n\tprintln(value)\n\tprintln(value)",
		},
		{
			"in a loop whose variable changes after them",
			"func f(n int) {\n\tfor range 3 {\n\t\tprintln(«n + 1»)\n\t\tprintln(n + 1)\n\t\tn++\n\t}\n}\n",
			"value := n + 1\n\t\tprintln(value)\n\t\tprintln(value)\n\t\tn++",
		},
		{
			"an element that a called function cannot reach",
			"func f(a, b int) {\n\tprintln(«a*b»)\n\t_ = g()\n\tprintln(a*b)\n}\n",
			"_ = g()\n\tprintln(value)",
		},
		{
			"a comparison that is a condition and a value",
			"func f(a, b int) {\n\tif «a > b» {\n\t\tprintln(a > b)\n\t}\n}\n",
			"value := a > b\n\tif value {\n\t\tprintln(value)",
		},
		{
			"interfaces compared inside one block",
			"func f(a, b any, ok bool) {\n\tif ok {\n\t\tprintln(«a == b»)\n\t\tprintln(a == b)\n\t}\n}\n",
			"value := a == b\n\t\tprintln(value)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, actions, root, files := offeredSmall(t, variableAllKind, smallDecls, tc.src)
			if len(actions) != 1 {
				t.Fatalf("offered %v", kinds(actions))
			}

			a := result[codeAction](t, c.ask(t, "codeAction/resolve", actions[0]))
			changed := editedFiles(t, a, root, files)

			if !strings.Contains(changed["a.go"], tc.want) {
				t.Errorf("no %q in\n%s", tc.want, changed["a.go"])
			}

			compiles(t, changed)
		})
	}
}

func TestServe_EveryOccurrenceIsNotExtractedWhereItCouldGiveSomethingElse(t *testing.T) {
	const notOffered = ""

	cases := []struct {
		name, src string
		reason    string
	}{
		{"one occurrence", "func f(a int) {\n\tprintln(«a+1»)\n}\n", notOffered},
		{"a call", "func f() {\n\tprintln(«g()»)\n\tprintln(g())\n}\n", notOffered},
		{"a new slice", "func f() {\n\tprintln(«[]int{1}»)\n\tprintln([]int{1})\n}\n", notOffered},
		{"a new pointer", "func f() {\n\tprintln(«&T{}»)\n\tprintln(&T{})\n}\n", notOffered},
		{"a function literal", "func f() {\n\tprintln(«func() {}»)\n\tprintln(func() {})\n}\n", notOffered},
		{"a variable assigned between", "func f(a int) {\n\tprintln(«a+1»)\n\ta = 2\n\tprintln(a+1)\n}\n", notOffered},
		{"a variable assigned in a loop", "func f(a int) {\n\tprintln(«a+1»)\n\tfor range 3 {\n\t\tprintln(a+1)\n\t\ta++\n\t}\n}\n", notOffered},
		{"a field assigned", "func f(t T) {\n\tprintln(«t.x»)\n\tt.x = 2\n\tprintln(t.x)\n}\n", "written"},
		{"the left of an assignment", "func f(p *T) {\n\tp.x = 1\n\tprintln(«p.x»)\n}\n", "written"},
		{"under &", "func f(s []int) {\n\tprintln(&s[0])\n\tprintln(«s[0]»)\n}\n", "address"},
		{"written through another pointer", "func f(p, q *T) {\n\tprintln(«p.x»)\n\tq.x = 2\n\tprintln(p.x)\n}\n", "may change"},
		{"an element written", "func f(s []int) {\n\tprintln(«s[0]+1»)\n\ts[0] = 2\n\tprintln(s[0]+1)\n}\n", "may change"},
		{"a map deleted from", "func f(m map[int]int) {\n\tprintln(«m[0]»)\n\tdelete(m, 0)\n\tprintln(m[0])\n}\n", "may change"},
		{"a call that may write", "func f(p *T) {\n\tprintln(«p.x»)\n\t_ = g()\n\tprintln(p.x)\n}\n", "may change"},
		{"a package variable and a call", "var n int\n\nfunc f() {\n\tprintln(«n+1»)\n\t_ = g()\n\tprintln(n+1)\n}\n", "may change"},
		{"a closure that writes it", "func f(a int) {\n\tinc := func() { a++ }\n\tprintln(«a+1»)\n\tinc()\n\tprintln(a+1)\n}\n", "may change"},
		{"a pointer to it", "func f(a int) {\n\tp := &a\n\tprintln(«a+1»)\n\t*p = 2\n\tprintln(a+1)\n}\n", "may change"},
		{"a channel receive between", "var n int\n\nfunc f(c chan int) {\n\tprintln(«n+1»)\n\t<-c\n\tprintln(n+1)\n}\n", "may change"},
		{"a closure run after a write", "func f(a int) {\n\th := func() { println(a + 1) }\n\tprintln(«a + 1»)\n\ta = 2\n\th()\n}\n", "function literal"},
		{"a nil check around each", "func f(p *T) {\n\tif p != nil {\n\t\tprintln(«p.x»)\n\t}\n\tif p != nil {\n\t\tprintln(p.x)\n\t}\n}\n", "exactly once"},
		{"a length check before", "func f(s []int) {\n\tif len(s) > 1 {\n\t\tprintln(«s[1]»)\n\t\tprintln(s[1])\n\t}\n\tif len(s) > 1 {\n\t\tprintln(s[1])\n\t}\n}\n", "exactly once"},
		{"a zero check", "func f(a, b int) {\n\tprintln(b != 0 && «a/b» > 1)\n\tprintln(a/b)\n}\n", "exactly once"},
		{"a shift by a count that may be negative", "func f(a, n int) {\n\tif n > 0 {\n\t\tprintln(«a<<n»)\n\t}\n\tif n > 1 {\n\t\tprintln(a<<n)\n\t}\n}\n", "exactly once"},
		{"interfaces compared in a branch", "func f(a, b any, ok bool) {\n\tif ok {\n\t\tprintln(«a == b»)\n\t}\n\tif ok {\n\t\tprintln(a == b)\n\t}\n}\n", "exactly once"},
		{"a call before the first", "func f(a, b int) {\n\tprintln(g(), «a/b»)\n\tprintln(a/b)\n}\n", "order"},
		{"constants of two types", "func f() {\n\tvar a int64 = «1<<2»\n\tvar b int = 1<<2\n\tprintln(a, b)\n}\n", "type"},
		{"a method value", "func (T) m() {}\n\nfunc f(t T) {\n\tprintln(«t.m»)\n\tprintln(t.m)\n}\n", "method value"},
		{"a second result", "func f(m map[int]int) {\n\tprintln(«m[0]»)\n\tv, ok := m[0]\n\tprintln(v, ok)\n}\n", "type"},
		{"a goto", "func f(a int) {\nagain:\n\tprintln(«a+1»)\n\tprintln(a+1)\n\tif a > 0 {\n\t\tgoto again\n\t}\n}\n", "goto"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, actions, _, _ := offeredSmall(t, variableAllKind, smallDecls, tc.src)

			if tc.reason == notOffered {
				if len(actions) != 0 {
					t.Fatalf("offered %v", kinds(actions))
				}

				return
			}

			if len(actions) != 1 {
				t.Fatalf("offered %v", kinds(actions))
			}

			r := c.ask(t, "codeAction/resolve", actions[0])
			if r.Error == nil || !strings.Contains(r.Error.Message, tc.reason) {
				t.Errorf("resolve = %+v %s", r.Error, r.Result)
			}
		})
	}
}

func TestServe_ExtractingOneConstant(t *testing.T) {
	t.Run("only the selected literal", func(t *testing.T) {
		c, actions, root, files := offeredSmall(t, constantOneKind, "package a\n\n",
			"func f() {\n\tprintln(\"x\", |\"x\")\n\tprintln(\"x\")\n}\n")
		if len(actions) != 1 {
			t.Fatalf("offered %v", kinds(actions))
		}

		a := result[codeAction](t, c.ask(t, "codeAction/resolve", actions[0]))
		changed := editedFiles(t, a, root, files)

		for _, want := range []string{"const constant = \"x\"", "println(\"x\", constant)", "println(\"x\")\n"} {
			if !strings.Contains(changed["a.go"], want) {
				t.Errorf("no %q in\n%s", want, changed["a.go"])
			}
		}

		compiles(t, changed)
	})

	for name, src := range map[string]string{
		"no other equal literal": "func f() {\n\tprintln(|\"x\", \"y\")\n}\n",
		"only an import path":    "import _ \"os\"\n\nfunc f() {\n\tprintln(|\"os\")\n}\n",
		"in a constant":          "const c = |\"x\"\n\nvar v = \"x\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, actions, _, _ := offeredSmall(t, constantOneKind, "package a\n\n", src)
			if len(actions) != 0 {
				t.Errorf("offered %v", kinds(actions))
			}
		})
	}
}

func TestServe_EliminatingADotImport(t *testing.T) {
	const head = "package a\n\nimport . |\"strings\"\n\n"

	t.Run("qualifies each use", func(t *testing.T) {
		c, actions, root, files := offeredSmall(t, dotImportKind, head,
			"type S struct {\n\tBuilder\n\tFields int\n}\n\nvar v = S{Fields: len(Fields(\"a b\"))}\n\n"+
				"func f(b *Builder) string {\n\tb.Grow(1)\n\t{\n\t\tstrings := 1\n\t\t_ = strings\n\t}\n\n\treturn ToUpper(Repeat(\"a\", v.Len()))\n}\n")
		if len(actions) != 1 {
			t.Fatalf("offered %v", kinds(actions))
		}

		a := result[codeAction](t, c.ask(t, "codeAction/resolve", actions[0]))
		changed := editedFiles(t, a, root, files)

		for _, want := range []string{
			"import \"strings\"", "\tstrings.Builder\n", "Fields: len(strings.Fields(\"a b\"))",
			"b *strings.Builder", "strings.ToUpper(strings.Repeat(\"a\", v.Len()))",
		} {
			if !strings.Contains(changed["a.go"], want) {
				t.Errorf("no %q in\n%s", want, changed["a.go"])
			}
		}

		compiles(t, changed)
	})

	for name, src := range map[string]string{
		"a local at a use":     "func f() {\n\tstrings := ToUpper(\"a\")\n\tprintln(strings, ToUpper(strings))\n}\n",
		"a package variable":   "var strings = ToUpper(\"a\")\n",
		"another import of it": "import s \"strings\"\n\nvar v = ToUpper(s.ToLower(\"a\"))\n",
		"another of that name": "import strings \"strconv\"\n\nvar v = ToUpper(strings.Itoa(1))\n",
	} {
		t.Run(name, func(t *testing.T) {
			c, actions, _, _ := offeredSmall(t, dotImportKind, head, src)
			if len(actions) != 1 {
				t.Fatalf("offered %v", kinds(actions))
			}

			r := c.ask(t, "codeAction/resolve", actions[0])
			if name == "another import of it" {
				if r.Error != nil {
					t.Fatal(r.Error)
				}

				return
			}

			if r.Error == nil || !strings.Contains(r.Error.Message, "strings") {
				t.Errorf("resolve = %+v %s", r.Error, r.Result)
			}
		})
	}

	t.Run("not on another import", func(t *testing.T) {
		_, actions, _, _ := offeredSmall(t, dotImportKind, "package a\n\n", "import |\"strings\"\n\nvar v = strings.ToUpper(\"a\")\n")
		if slices.Contains(kinds(actions), dotImportKind) {
			t.Errorf("offered %v", kinds(actions))
		}
	})
}

func TestServe_AnExtractedVariableKeepsTheIndentationOfAnUnformattedFile(t *testing.T) {
	cases := []struct{ kind, src, want string }{
		{
			variableAllKind,
			"func f(a int) {\n  x := «a+1»\n  println(x, a+1)\n}\n",
			"  value := a+1\n  x := value\n  println(x, value)\n",
		},
		{
			"refactor.extract.variable",
			"func f(a int) {\n  x := «a+1»\n  println(x)\n}\n",
			"  value := a+1\n  x := value\n",
		},
	}

	for _, tc := range cases {
		c, actions, root, files := offeredSmall(t, tc.kind, "package a\n\n", tc.src)
		if len(actions) != 1 {
			t.Fatalf("offered %v", kinds(actions))
		}

		a := result[codeAction](t, c.ask(t, "codeAction/resolve", actions[0]))
		changed := editedFiles(t, a, root, files)

		if !strings.Contains(changed["a.go"], tc.want) {
			t.Errorf("no %q in\n%q", tc.want, changed["a.go"])
		}
	}
}

// The files of the folder that the default build leaves out count too.
func TestServe_EliminatingADotImportHeedsOtherBuildConfigurations(t *testing.T) {
	const head = "package a\n\nimport . |\"strings\"\n\n"

	for name, tc := range map[string]struct{ file, text, want string }{
		"the package name in a constrained file": {"w.go", "//go:build foo\n\npackage a\n\nfunc strings() {}\n", "w.go:5"},
		"the package name in a test file":        {"w_test.go", "package a\n\nvar strings = 1\n", "w_test.go:3"},
		"a used name declared elsewhere":         {"w_plan9.go", "package a\n\nfunc ToUpper(s string) string { return s }\n", "w_plan9.go:3"},
	} {
		t.Run(name, func(t *testing.T) {
			text, within := markedSelection(t, head+"var v = ToUpper(\"a\")\n")
			root := writeFiles(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text, tc.file: tc.text})
			c := refactorClient(t, root, true)

			actions := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within, dotImportKind)
			if len(actions) != 1 {
				t.Fatalf("offered %v", kinds(actions))
			}

			r := c.ask(t, "codeAction/resolve", actions[0])
			if r.Error == nil || !strings.Contains(r.Error.Message, tc.want) {
				t.Errorf("resolve = %+v %s, want %q", r.Error, r.Result, tc.want)
			}
		})
	}
}
