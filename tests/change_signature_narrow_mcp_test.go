package tests_test

import (
	"strings"
	"testing"
)

const narrowTypes = `package p

type I interface{ M() int }

type T struct{ N int }

func (t *T) M() int { return t.N }

type Other struct{}

func (Other) M() int { return 0 }
`

func narrowReturn(returns ...string) map[string]any {
	return map[string]any{"function_name": "New", "source_file": "p/f.go", "subcommand": "narrow_return", "returns": returns}
}

func narrowParam(params ...map[string]any) map[string]any {
	return map[string]any{"function_name": "Use", "source_file": "p/f.go", "subcommand": "narrow_param", "params": params}
}

func TestChangeSignature_NarrowReturnDropsAssertions(t *testing.T) {
	files := map[string]string{
		"p/types.go": narrowTypes,
		"p/f.go":     "package p\n\nfunc New() I {\n\treturn &T{}\n}\n\nfunc keep() I { return New() }\n",
		"p/in_test.go": `package p

import "testing"

func TestNew(t *testing.T) {
	v, ok := New().(*T)
	if !ok || v.N != 0 {
		t.Fatal(v)
	}
}
`,
		"p/ext_test.go": `package p_test

import (
	"testing"

	"example.com/threadmcp/p"
)

func TestExt(t *testing.T) {
	v := p.New()
	if v == nil {
		t.Fatal("nil")
	}
	v.(*p.T).N = 2
}
`,
		"q/q.go": `package q

import "example.com/threadmcp/p"

func Direct() int { return p.New().(*p.T).N }

func ThroughVariable() int {
	a := p.New()
	b := a
	return b.(*p.T).N + a.M()
}

func Asserted(o *p.T) bool {
	v := p.New()
	v = o
	return v.(*p.T) == nil
}

func StillInterface() int {
	var i p.I = p.New()
	return i.(*p.T).N
}
`,
	}

	dir, res := runDeref(t, files, narrowReturn("*T"))
	if res.IsError {
		t.Fatalf("narrow_return: %s", errText(res))
	}

	for _, want := range []struct{ file, text string }{
		{"p/f.go", "func New() *T {"},
		{"p/f.go", "func keep() I { return New() }"},
		{"p/in_test.go", "v, ok := New(), true"},
		{"p/ext_test.go", "\tv.N = 2"},
		{"q/q.go", "return p.New().N }"},
		{"q/q.go", "return b.N + a.M()"},
		{"q/q.go", "return i.(*p.T).N"},
		{"q/q.go", "return v == nil"},
	} {
		assertFileContains(t, dir, want.file, want.text)
	}

	goVets(t, dir, "")
}

func TestChangeSignature_NarrowFixesImports(t *testing.T) {
	files := map[string]string{
		"iface/i.go": "package iface\n\ntype I interface{ M() int }\n",
		"impl/t.go":  "package impl\n\ntype T struct{ N int }\n\nfunc (t *T) M() int { return t.N }\n",
		"p/make.go":  "package p\n\nimport \"example.com/threadmcp/impl\"\n\nfunc mk() *impl.T { return &impl.T{} }\n",
		"p/f.go":     "package p\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/threadmcp/iface\"\n)\n\nfunc New() iface.I {\n\tfmt.Println()\n\treturn mk()\n}\n",
		"q/q.go":     "package q\n\nimport (\n\t\"example.com/threadmcp/impl\"\n\t\"example.com/threadmcp/p\"\n)\n\nfunc Q() int { return p.New().(*impl.T).N }\n",
	}

	dir, res := runDeref(t, files, narrowReturn("*impl.T"))
	if res.IsError {
		t.Fatalf("narrow_return: %s", errText(res))
	}

	assertFileContains(t, dir, "p/f.go", "func New() *impl.T {")

	if strings.Contains(fileText(t, dir, "p/f.go"), "example.com/threadmcp/iface") || strings.Contains(fileText(t, dir, "q/q.go"), "example.com/threadmcp/impl") {
		t.Errorf("unused import kept:\n%s\n%s", fileText(t, dir, "p/f.go"), fileText(t, dir, "q/q.go"))
	}

	goVets(t, dir, "")
}

func TestChangeSignature_NarrowParamInGroup(t *testing.T) {
	files := map[string]string{
		"p/types.go": narrowTypes,
		"p/f.go":     "package p\n\nfunc Use(a, b I, n int) int {\n\treturn a.(*T).N + b.(*T).N + n\n}\n",
		"q/q.go":     "package q\n\nimport \"example.com/threadmcp/p\"\n\nfunc Q(i p.I) int { return p.Use(i, &p.T{}, 1) }\n",
	}

	dir, res := runDeref(t, files, narrowParam(param("a", "I"), param("b", "*T"), param("n", "int")))
	if res.IsError {
		t.Fatalf("narrow_param: %s", errText(res))
	}

	assertFileContains(t, dir, "p/f.go", "func Use(a I, b *T, n int) int {")
	assertFileContains(t, dir, "p/f.go", "return a.(*T).N + b.N + n")
	goVets(t, dir, "")
}

// A nil interface and a nil pointer in an interface differ, and a package the
// change does not edit must keep compiling.
func TestChangeSignature_NarrowRefuses(t *testing.T) {
	const ret = "package p\n\nfunc New() I { return &T{} }\n"

	const maybe = "package p\n\nvar shared *T\n\nfunc New() I { return shared }\n"

	use := func(body string) string { return "package q\n\nimport \"example.com/threadmcp/p\"\n\n" + body + "\n" }

	cases := []struct {
		name, f, q, want string
		args             map[string]any
	}{
		{"returns nil", "package p\n\nfunc New() I { return nil }\n", "", "returns nil", narrowReturn("*T")},
		{"returns another type", "package p\n\nfunc New() I { return Other{} }\n", "", "Other", narrowReturn("*T")},
		{"named result", "package p\n\nfunc New() (i I) {\n\tdefer func() { _ = i }()\n\treturn &T{}\n}\n", "", "named result", narrowReturn("*T")},
		{"recovers", "package p\n\nfunc New() I {\n\tdefer func() { recover() }()\n\treturn &T{}\n}\n", "", "recovered panic", narrowReturn("*T")},
		{"maybe nil compared", maybe, use("func Q() bool { return p.New() == nil }"), "compared with nil", narrowReturn("*T")},
		{"maybe nil in switch", maybe, use("func Q() int {\n\tswitch p.New() {\n\tcase nil:\n\t\treturn 1\n\t}\n\treturn 0\n}"), "compared with nil", narrowReturn("*T")},
		{"reassigned and compared", ret, use("func Q(o *p.T) bool {\n\tv := p.New()\n\tv = o\n\treturn v == nil\n}"), "compared with nil", narrowReturn("*T")},
		{"nil assigned", ret, use("func Q() any {\n\tv := p.New()\n\tv = nil\n\treturn v\n}"), "assigned nil", narrowReturn("*T")},
		{"func value in a package it does not edit", ret, use("var F func() p.I = p.New"), "q/q.go:5", narrowReturn("*T")},
		{"assertion to another type", ret, use("func Q() bool {\n\t_, ok := p.New().(p.Other)\n\treturn ok\n}"), "q/q.go:6", narrowReturn("*T")},
		{"type switch", ret, use("func Q() int {\n\tswitch p.New().(type) {\n\tcase *p.T:\n\t\treturn 1\n\t}\n\treturn 0\n}"), "q/q.go:6", narrowReturn("*T")},
		{"new type is an interface", ret, "", "concrete type", narrowReturn("any")},
		{"unknown type", ret, "", "Missing", narrowReturn("*Missing")},
		{"old type is concrete", "package p\n\nfunc New() *T { return &T{} }\n", "", "interface", narrowReturn("T")},
		{"nothing changes", ret, "", "no result changes", narrowReturn("I")},
		{"result count", ret, "", "all 1 results", narrowReturn("*T", "error")},
		{"nil argument", "package p\n\nfunc Use(i I) {}\n", use("func Q() { p.Use(nil) }"), "passes nil", narrowParam(param("i", "*T"))},
		{"interface argument", "package p\n\nfunc Use(i I) {}\n", use("func Q(i p.I) { p.Use(i) }"), "q/q.go:5", narrowParam(param("i", "*T"))},
		{"param compared with nil", "package p\n\nfunc Use(i I) bool { return i == nil }\n", "", "compared with nil", narrowParam(param("i", "*T"))},
		{"param of a func value", "package p\n\nfunc Use(i I) {}\n", use("func Q() {\n\tf := p.Use\n\tf(nil)\n}"), "func value", narrowParam(param("i", "*T"))},
		{"two params", "package p\n\nfunc Use(a, b I) {}\n", "", "only one", narrowParam(param("a", "*T"), param("b", "*T"))},
		{"renamed param", "package p\n\nfunc Use(a I) {}\n", "", "only one", narrowParam(param("b", "*T"))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"p/types.go": narrowTypes, "p/f.go": tc.f}
			if tc.q != "" {
				files["q/q.go"] = tc.q
			}

			dir, res := runDeref(t, files, tc.args)
			if !res.IsError || !strings.Contains(errText(res), tc.want) {
				t.Errorf("want a refusal containing %q, got IsError=%v %s", tc.want, res.IsError, errText(res))
			}

			for path, src := range files {
				if fileText(t, dir, path) != src {
					t.Errorf("%s changed:\n%s", path, fileText(t, dir, path))
				}
			}
		})
	}
}

func TestChangeSignature_NarrowMethodUnderEveryConfiguration(t *testing.T) {
	dir, res := runDeref(t, map[string]string{
		"p/types.go": narrowTypes,
		"p/f.go":     "package p\n\ntype F struct{}\n\nfunc (F) Make() (I, error) { return &T{}, nil }\n",
		"p/f_linux.go": `package p

func linux() int {
	v, err := F{}.Make()
	if err != nil || v == nil {
		return 0
	}

	t, ok := (v).(*T)
	_ = ok
	return t.N
}
`,
		"p/f_windows.go": "package p\n\nfunc windows() int {\n\tv, _ := F{}.Make()\n\treturn v.(*T).N\n}\n",
	}, map[string]any{"function_name": "F.Make", "source_file": "p/f.go", "subcommand": "narrow_return", "returns": []string{"*T", "error"}})
	if res.IsError {
		t.Fatalf("narrow_return: %s", errText(res))
	}

	assertFileContains(t, dir, "p/f.go", "func (F) Make() (*T, error) {")
	assertFileContains(t, dir, "p/f_linux.go", "t, ok := (v), true")
	assertFileContains(t, dir, "p/f_windows.go", "return v.N")
	goVets(t, dir, "")
}

func TestChangeSignature_NarrowRefusesInterfaceMethod(t *testing.T) {
	dir, res := runDeref(t, map[string]string{
		"p/types.go": narrowTypes,
		"p/f.go":     "package p\n\ntype Maker interface{ Make() I }\n\ntype F struct{}\n\nfunc (F) Make() I { return &T{} }\n",
	}, map[string]any{"function_name": "F.Make", "source_file": "p/f.go", "subcommand": "narrow_return", "returns": []string{"*T"}})

	if !res.IsError || !strings.Contains(errText(res), "Maker") {
		t.Errorf("want a refusal naming Maker, got IsError=%v %s", res.IsError, errText(res))
	}

	assertFileContains(t, dir, "p/f.go", "func (F) Make() I {")
}
