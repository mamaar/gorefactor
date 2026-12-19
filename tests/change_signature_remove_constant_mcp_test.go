package tests_test

import (
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestChangeSignature_RemoveParamPutsTheConstantOfEveryCallInTheBody(t *testing.T) {
	const use = "\n\nfunc Use() {\n"

	for _, tc := range []struct {
		name   string
		src    string
		params []map[string]any
		want   []string
		omit   string
	}{
		{
			"literal", "func f(n int, deep bool) int {\n\tif deep {\n\t\treturn n\n\t}\n\n\treturn 0\n}" + use + "\tf(1, true)\n\tf(2, true)\n}\n",
			[]map[string]any{param("n", "int")},
			[]string{"func f(n int) int {\n\tif true {", "f(1)", "f(2)"}, "deep",
		},
		{
			"named constant of the parameter's type", "type id string\n\nconst kari id = \"k\"\n\nfunc g(id) {}\n\nfunc f(who id) { g(who); _ = string(who) + \"x\" }" + use + "\tf(kari)\n}\n",
			nil,
			[]string{"func f() { g(kari); _ = string(kari) + \"x\" }", "\tf()\n"}, "who",
		},
		{
			"parameter named like the constant", "const who = \"k\"\n\nfunc f(who string) string { return who }" + use + "\tcall := f\n\t_ = call\n}\n\nvar _ = 1\n",
			nil, nil, "",
		},
		{
			"untyped constant of another type keeps the parameter's", "func f(d float64) float64 { return d / 2 }" + use + "\tf(5)\n}\n",
			nil,
			[]string{"var d float64 = 5", "return d / 2", "\tf()\n"}, "",
		},
		{
			"arithmetic on an integer", "func f(n int) float64 { return float64(n / 2.0) }" + use + "\tf(5)\n}\n",
			nil,
			[]string{"n := 5", "n / 2.0"}, "",
		},
		{
			"nil", "type opts struct{ a int }\n\nfunc f(o *opts) int {\n\tif o != nil {\n\t\treturn o.a\n\t}\n\n\treturn 0\n}" + use + "\tf(nil)\n}\n",
			nil,
			[]string{"func f() int {\n\tvar o *opts\n", "if o != nil"}, "",
		},
		{
			"nil passed on and returned", "type T struct{ a int }\n\nfunc g(*T, int) {}\n\nfunc f(o *T) *T { g(o, 1); return o }" + use + "\tf(nil)\n}\n",
			nil,
			[]string{"func f() *T { g(nil, 1); return nil }"}, "",
		},
		{
			"nil stored", "type T struct{ a int }\n\ntype S struct{ t *T }\n\nfunc f(o *T) (S, []*T, map[int]*T) {\n\tvar s S\n\ts.t = o\n\tvar p *T = o\n\ts.t = p\n\n\treturn S{t: o}, []*T{o}, map[int]*T{1: o}\n}" + use + "\tf(nil)\n}\n",
			nil,
			[]string{"s.t = nil", "var p *T = nil", "return S{t: nil}, []*T{nil}, map[int]*T{1: nil}"}, "",
		},
		{
			"nil interface passed on as an interface", "func g(any) {}\n\nfunc f(e error) { g(e) }" + use + "\tf(nil)\n}\n",
			nil,
			[]string{"func f() { g(nil) }"}, "",
		},
		{
			"nil pointer that an interface would hold", "type T struct{ a int }\n\nfunc g(any) {}\n\nfunc f(o *T) { g(o) }" + use + "\tf(nil)\n}\n",
			nil,
			[]string{"var o *T\n", "g(o)"}, "",
		},
		{
			"nil pointer returned as an interface", "type T struct{}\n\nfunc (*T) Error() string { return \"e\" }\n\nfunc f(o *T) error { return o }" + use + "\tf(nil)\n}\n",
			nil,
			[]string{"var o *T\n", "return o"}, "",
		},
		{
			"nil a generic call takes its type from", "func g[E any](xs []E) int { return len(xs) }\n\nfunc f(xs []int) int { return g(xs) }" + use + "\tf(nil)\n}\n",
			nil,
			[]string{"var xs []int\n", "g(xs)"}, "",
		},
		{
			"nil that declares a variable", "type T struct{ a int }\n\nfunc f(o *T) *T {\n\tp := o\n\n\treturn p\n}" + use + "\tf(nil)\n}\n",
			nil,
			[]string{"var o *T\n", "p := o"}, "",
		},
		{
			"nil spread over a variadic parameter", "func g(xs ...int) {}\n\nfunc f(xs []int) { g(xs...) }" + use + "\tf(nil)\n}\n",
			nil,
			[]string{"var xs []int\n", "g(xs...)"}, "",
		},
		{
			"nil as one variadic argument", "func g(xs ...[]int) {}\n\nfunc f(xs []int) { g(nil, xs) }" + use + "\tf(nil)\n}\n",
			nil,
			[]string{"g(nil, nil)"}, "",
		},
		{
			"assigned in the body", "func f(s string) string {\n\ts += \"x\"\n\n\treturn s\n}" + use + "\tf(\"a\")\n}\n",
			nil,
			[]string{"s := \"a\"", "s += \"x\""}, "",
		},
		{
			"constant shadowed at a use", "const c = \"a\"\n\nfunc f(s string) string {\n\tc := \"b\"\n\n\treturn c + s\n}" + use + "\tf(c)\n}\n",
			nil,
			[]string{"s := c", "return c + s"}, "",
		},
		{
			"interface parameter", "func f(v any) bool { _, ok := v.(int); return ok }" + use + "\tf(1)\n}\n",
			nil,
			[]string{"var v any = 1"}, "",
		},
		{
			"import only the parameter's type used", "func f(d time.Duration) int { return int(d / 2) }" + use + "\tf(5)\n}\n",
			nil,
			[]string{"\"time\"", "var d time.Duration = 5"}, "",
		},
		{
			"recursion that hands the parameter on", "func f(n int, s string) string {\n\tif n == 0 {\n\t\treturn s\n\t}\n\n\treturn f(n-1, s)\n}" + use + "\tf(3, \"a\")\n}\n",
			[]map[string]any{param("n", "int")},
			[]string{"return \"a\"", "return f(n - 1)", "\tf(3)\n"}, "",
		},
		{
			"use in another argument of a recursive call", "func f(n int, s string) string {\n\tif n == 0 {\n\t\treturn s\n\t}\n\n\treturn f(n-len(s), s)\n}" + use + "\tf(3, \"a\")\n}\n",
			[]map[string]any{param("n", "int")},
			[]string{"s := \"a\"", "f(n - len(s))", "\tf(3)\n"}, "",
		},
		{
			"literal next to literals", "func g(...string) {}\n\nfunc f(x, q string) {\n\tg(\"?\"+q, x+q+\"b\"+q, q+x+q)\n\tg(\"a\"+\"b\", \"a\"+\n\t\tq)\n}" + use + "\tf(\"c\", \"q=1\")\n}\n",
			[]map[string]any{param("x", "string")},
			[]string{`g("?q=1", x+"q=1bq=1", "q=1"+x+"q=1")`, "g(\"a\"+\"b\", \"a\"+\n\t\t\"q=1\")"}, "",
		},
		{
			"named constant next to a literal", "const c = \"c\"\n\nfunc f(q string) string { return \"?\" + q }" + use + "\tf(c)\n}\n",
			nil,
			[]string{`return "?" + c`}, "",
		},
		{
			"operator expression", "const a, b = true, false\n\nfunc g(bool) {}\n\nfunc f(v bool) bool { g(v); return !v }" + use + "\tf(a || b)\n}\n",
			nil,
			[]string{"g(a || b)", "return !(a || b)"}, "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header := "package p\n\n"
			if strings.Contains(tc.src, "time.") {
				header += "import \"time\"\n\n"
			}

			dir := writeInlineWorkspace(t, map[string]string{"p/p.go": header + tc.src})
			goVets(t, dir, "")

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			args := removeParamArgs("f", "p/p.go", tc.params...)

			if tc.want == nil {
				res, text := sdCall(t, sess, "change_signature", args)
				if !res.IsError {
					t.Errorf("want a refusal, got %s", text)
				}

				return
			}

			changeSigOK(t, sess, args)

			for _, want := range tc.want {
				assertFileContains(t, dir, "p/p.go", want)
			}

			if tc.omit != "" {
				assertFileOmits(t, dir, "p/p.go", tc.omit)
			}

			goVets(t, dir, "")
		})
	}
}

func TestChangeSignature_RemoveParamConstantFromAnotherPackage(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/p.go":      "package p\n\nconst Deep = \"d\"\n\nfunc Own(s string) string { return s }\n\nfunc Other(s string) string { return s }\n\nfunc Both(s string) string { return s }\n",
		"q/q.go":      "package q\n\nimport \"example.com/threadmcp/p\"\n\nconst Local = \"l\"\n\nvar _ = p.Own(p.Deep) + p.Other(Local) + p.Both(Local) + p.Both(\"l\")\n",
		"p/p_test.go": "package p\n\nconst testOnly = \"d\"\n\nfunc inTest(s string) string { return s }\n\nvar _ = inTest(testOnly)\n",
	})
	goVets(t, dir, "")

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	changeSigOK(t, sess, removeParamArgs("Own", "p/p.go"))
	assertFileContains(t, dir, "p/p.go", "func Own() string { return Deep }")

	changeSigOK(t, sess, removeParamArgs("Both", "p/p.go"))
	assertFileContains(t, dir, "p/p.go", "func Both() string { return \"l\" }")

	changeSigOK(t, sess, removeParamArgs("inTest", "p/p_test.go"))
	assertFileContains(t, dir, "p/p_test.go", "func inTest() string { return testOnly }")

	res, text := sdCall(t, sess, "change_signature", removeParamArgs("Other", "p/p.go"))
	if !res.IsError || !strings.Contains(text, "Local") {
		t.Errorf("want a refusal that names Local, got %v %s", res.IsError, text)
	}

	goVets(t, dir, "")
}

func TestChangeSignature_RemoveParamRefusesAConstantTheBodyCannotHave(t *testing.T) {
	files := map[string]string{
		"p/p.go": "package p\n\nfunc differ(s string) string { return s }\n\nfunc variable(s string) string { return s }\n\nfunc uncalled(s string) string { return s }\n\n" +
			"func rest(xs ...int) int { return len(xs) }\n\nfunc onlyInTest(s string) string { return s }\n\nfunc shadowed(s, c string) string { return s + c }\n\nconst c = \"c\"\n\n" +
			"func tagged(s string) string { return s }\n\n" +
			"func changed(n int, s string) string {\n\tif n == 0 {\n\t\treturn s\n\t}\n\n\ts += \"x\"\n\n\treturn changed(n-1, s)\n}\n\nvar _ = changed(1, \"a\")\n\n" +
			"func typed(v any) any { return v }\n\nvar _, _ = typed(1), typed(int64(1))\n\nvar v = \"v\"\n\nvar _ = differ(\"a\") + differ(\"b\") + variable(v) + shadowed(c, \"x\") + tagged(\"a\")\n\nvar _ = rest()\n",
		"p/p_test.go": "package p\n\nconst testOnly = \"t\"\n\nvar _ = onlyInTest(testOnly)\n",
		"p/tagged.go": "//go:build tagx\n\npackage p\n\nvar _ = tagged(\"b\")\n",
	}
	dir := writeInlineWorkspace(t, files)
	goVets(t, dir, "", "tagx")

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	for _, tc := range []struct {
		fn     string
		params []map[string]any
		want   string
	}{
		{"differ", nil, "passes \"a\" but "},
		{"variable", nil, "passes v, which is not a constant"},
		{"uncalled", nil, "no call passes"},
		{"rest", nil, "parameter xs of rest is used in its body"},
		{"onlyInTest", nil, "testOnly"},
		{"shadowed", []map[string]any{param("c", "string")}, "cannot name c"},
		{"tagged", nil, "tagged.go:5"},
		{"changed", []map[string]any{param("n", "int")}, "passes s, which is not a constant"},
		{"typed", nil, "passes int64(1)"},
	} {
		res, text := sdCall(t, sess, "change_signature", removeParamArgs(tc.fn, "p/p.go", tc.params...))
		if !res.IsError || !strings.Contains(text, tc.want) {
			t.Errorf("%s: want a refusal with %q, got %v %s", tc.fn, tc.want, res.IsError, text)
		}
	}

	assertFileUnchanged(t, dir, "p/p.go", files["p/p.go"])
}

func TestChangeSignature_RemoveParamPropagatesTheConstantToEveryBody(t *testing.T) {
	const src = "package p\n\ntype runner interface{ run(deep bool) bool }\n\ntype a struct{}\n\nfunc (a) run(deep bool) bool { return deep }\n\n" +
		"type b struct{}\n\nfunc (b) run(all bool) bool { return !all }\n\nfunc use(r runner) bool { return r.run(true) }\n\nvar _ = use(a{}) && use(b{})\n"

	dir := writeInlineWorkspace(t, map[string]string{"p/p.go": src, "p/q.go": "package p\n\nvar _ = a{}.run(true)\n"})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	args := removeParamArgs("a.run", "p/p.go")
	args["propagate"] = true
	changeSigOK(t, sess, args)

	for _, want := range []string{"run() bool }", "func (a) run() bool { return true }", "func (b) run() bool { return !true }", "r.run()"} {
		assertFileContains(t, dir, "p/p.go", want)
	}

	goVets(t, dir, "")
}
