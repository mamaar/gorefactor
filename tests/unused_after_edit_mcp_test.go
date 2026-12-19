package tests_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestChangeSignature_RemoveParamCleansUpWhatOnlyTheArgumentUsed(t *testing.T) {
	const decls = "package p\n\nvar n int\n\ntype T struct{ n int }\n\nfunc load() int { n++; return n }\n\nfunc two() (int, error) { n++; return n, nil }\n\nfunc f(a, b int) int { return a }\n"

	for _, tc := range []struct{ name, body, want string }{
		{"value without a call goes", "x := 2\nf(1, x)", "f(1)"},
		{"call is kept", "x := load()\nf(1, x)", "load()\nf(1)"},
		{"one of several results", "x, err := two()\nf(1, x)\nprintln(err)", "_, err := two()\nf(1)\nprintln(err)"},
		{"every result", "x, _ := two()\nf(1, x)", "two()\nf(1)"},
		{"both variables of one statement", "x, y := two()\nf(1, x)\nif y != nil {\n\tf(2, x)\n}", "_, y := two()\nf(1)\nif y != nil {\n\tf(2)\n}"},
		{"no new variable is left", "a, err := two()\nprintln(a, err)\nx, err := two()\nf(1, x)\nprintln(err)", "a, err := two()\nprintln(a, err)\n_, err = two()\nf(1)\nprintln(err)"},
		{"values that fed it go too", "a := 1\nb := a + 1\nx := b\nf(1, x)", "f(1)"},
		{"assigned twice", "var x int\nx = load()\nf(1, x)\nx = 3\nf(2, x)", "load()\nf(1)\nf(2)"},
		{"var with a type", "var x int = load()\nf(1, x)", "load()\nf(1)"},
		{"var among others", "var x, y = 1, 2\nf(y, x)", "var _, y = 1, 2\nf(y)"},
		{"pair of values", "x, y := load(), 2\nf(1, x)\nf(1, y)", "_, _ = load(), 2\nf(1)\nf(1)"},
		{"map lookup", "m := map[int]int{}\nx, ok := m[1]\nf(1, x)\nprintln(ok)", "m := map[int]int{}\n_, ok := m[1]\nf(1)\nprintln(ok)"},
		{"builtin call", "x := cap(make([]int, load()))\nf(1, x)", "_ = cap(make([]int, load()))\nf(1)"},
		{"builtin call without effect", "s := []int{1}\nx := len(s)\nf(1, x)", "f(1)"},
		{"receive", "c := make(chan int, 1)\nc <- 1\nx := <-c\nf(1, x)", "c := make(chan int, 1)\nc <- 1\n<-c\nf(1)"},
		{"select case", "c := make(chan int, 1)\nc <- 1\nselect {\ncase x := <-c:\n\tf(1, x)\n}", "c := make(chan int, 1)\nc <- 1\nselect {\ncase <-c:\n\tf(1)\n}"},
		{"init statement", "if x := load(); n > 0 {\n\tf(1, x)\n}", "if load(); n > 0 {\n\tf(1)\n}"},
		{"init statement without a call", "if x := n; n > 0 {\n\tf(1, x)\n}", "if _ = n; n > 0 {\n\tf(1)\n}"},
		{"range value", "for i, x := range []int{1} {\n\tf(i, x)\n}", "for i := range []int{1} {\n\tf(i)\n}"},
		{"range value alone", "for _, x := range []int{1} {\n\tf(1, x)\n}", "for range []int{1} {\n\tf(1)\n}"},
		{"range key", "for i, x := range []int{1} {\n\tf(x, i)\n}", "for _, x := range []int{1} {\n\tf(x)\n}"},
		{"type switch variable", "switch x := any(n).(type) {\ncase int:\n\tf(1, x)\n}", "switch any(n).(type) {\ncase int:\n\tf(1)\n}"},
		{"written in a closure", "x := 1\ng := func() { x = load() }\ng()\nf(1, x)", "g := func() { load() }\ng()\nf(1)"},
		{"call that loses its argument", "x := f(1, 2)\nf(1, x)", "_ = f(1)\nf(1)"},
		{"comment after it", "x := 2 // two\nf(1, x)", "f(1)"},
		{"still used elsewhere", "x := load()\nf(1, x)\nprintln(x)", "x := load()\nf(1)\nprintln(x)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			indent := func(body string) string { return "\t" + strings.ReplaceAll(body, "\n", "\n\t") + "\n" }
			dir := writeInlineWorkspace(t, map[string]string{
				"p/f.go":   decls,
				"p/use.go": "package p\n\nfunc Use() {\n" + indent(tc.body) + "}\n",
			})

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			changeSigOK(t, sess, removeParamArgs("f", "p/f.go", param("a", "int")))

			got, want := readFile(t, dir+"/p/use.go"), "package p\n\nfunc Use() {\n"+indent(tc.want)+"}\n"
			if got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}

			goVets(t, dir, "")
		})
	}
}

func TestChangeSignature_RemoveParamDropsTheImportOfAValueThatGoes(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/f.go":   "package p\n\nfunc f(a, b int) int { return a }\n",
		"p/use.go": "package p\n\nimport (\n\t\"fmt\"\n\t\"math\"\n)\n\nfunc Use() {\n\tx := math.MaxInt8\n\tfmt.Println(f(1, x))\n}\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	changeSigOK(t, sess, removeParamArgs("f", "p/f.go", param("a", "int")))

	assertFileOmits(t, dir, "p/use.go", "math")
	assertFileContains(t, dir, "p/use.go", "{\n\tfmt.Println(f(1))\n}")
	goVets(t, dir, "")
}

func TestChangeSignature_RemoveParamLeavesAVariableThatWasUnusedBefore(t *testing.T) {
	use := "package p\n\nfunc Use() {\n\tx := 1\n\tf(1, 2)\n}\n"
	dir := writeInlineWorkspace(t, map[string]string{"p/f.go": "package p\n\nfunc f(a, b int) int { return a }\n", "p/use.go": use})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	changeSigOK(t, sess, removeParamArgs("f", "p/f.go", param("a", "int")))

	assertFileContains(t, dir, "p/use.go", "\tx := 1\n\tf(1)\n")
}

func TestInlineFunction_DropsTheImportOnlyTheCallUsed(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/f.go":   "package p\n\nfunc f(x int) int { return 7 }\n",
		"p/use.go": "package p\n\nimport \"math\"\n\nfunc Use() int { return f(math.MaxInt8) }\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "inline_function", map[string]any{"function_name": "f", "source_file": "p/f.go"})

	if out["skipped_sites"] != nil {
		t.Errorf("skipped_sites = %v, want none", out["skipped_sites"])
	}

	assertFileOmits(t, dir, "p/use.go", "math")
	goVets(t, dir, "")
}

func TestInlineFunction_ReportsAnImportItLeavesUnused(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/f.go":   "package p\n\nimport \"strconv\"\n\nfunc f(x int) string { return strconv.Itoa(7) }\n",
		"p/use.go": "package p\n\nimport (\n\t\"math\"\n)\n\nfunc Use() string { return f(math.MaxInt8) }\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "inline_function", map[string]any{"function_name": "f", "source_file": "p/f.go"})

	if !strings.Contains(fmt.Sprint(out["skipped_sites"]), "\"math\" imported and not used") {
		t.Errorf("skipped_sites = %v, want the import of math", out["skipped_sites"])
	}
}
