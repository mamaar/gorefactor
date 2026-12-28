package lsp

import (
	"path/filepath"
	"strings"
	"testing"
)

// The fields marked «» are the ones a rename at the first of them changes.
func TestServe_RenamesFieldsOfUnnamedAndLocalStructs(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"a table", `func f() {
	for _, tt := range []struct{ «name» string }{{«name»: "a"}, {"b"}} {
		_ = tt.«name»
	}
	_ = []struct{ name string }{{name: "another"}}
}`},
		{"a local type", `func f() {
	type local struct{ «name» int }
	_ = local{«name»: 1}.«name»
}
func g() {
	type local struct{ name int }
	_ = local{}.name
}`},
		{"a nested struct", `type T struct{ in struct{ «name» int } }
func f(t T) int { return t.in.«name» }`},
		{"passed to a function", `func run(cases []struct{ «name» string }) { _ = cases[0].«name» }
func f() {
	cases := []struct{ «name» string }{{«name»: "a"}}
	run(cases)
	_ = cases[0].«name»
}`},
		{"assigned, returned, sent and stored", `var a struct{ «name» int }
var b struct{ «name» int }
var c = []struct{ «name» int }{a}
var m map[string]struct{ «name» int }
var ch chan struct{ «name» int }
func f() struct{ «name» int } {
	b = a
	m[""] = b
	ch <- c[0]
	var d struct{ «name» int }
	d = <-ch
	return d
}
var _ = f().«name»
var other struct{ name int }`},
		{"compared and appended", `var a struct{ «name» int }
var b struct{ «name» int }
var c []struct{ «name» int }
var _ = a == b
func f() { c = append(c, b) }`},
		{"a generic function", `func same[T any](a, b T) {}
var a struct{ «name» int }
func f() {
	var b struct{ «name» int }
	same(a, b)
}`},
		{"a constraint", `func get[T ~struct{ «name» int }](t T) {}
type N struct{ «name» int }
func f() { get(N{}) }`},
		{"converted to a named type", `var a struct{ «name» int }
type N struct{ «name» int }
var _ = N(a).«name»`},
		{"a function type", `var h func(struct{ «name» int })
func g(v struct{ «name» int }) { _ = v.«name» }
func f() { h = g }`},
		{"a method of an interface", `type I interface{ M(struct{ «name» int }) }
type S struct{}
func (S) M(v struct{ «name» int }) { _ = v.«name» }
var _ I = S{}`},
		{"asserted from an interface", `var a struct{ «name» int }
func f() {
	var x any = a
	_ = x.(struct{ «name» int }).«name»
}`},
		{"copied", `var a []struct{ «name» int }
var b []struct{ «name» int }
func f() { copy(a, b) }`},
		{"ranged into a variable", `var s []struct{ «name» int }
var v struct{ «name» int }
func f() {
	for _, v = range s {
	}
}`},
		{"ranged over a function", `var seq func(func(struct{ «name» int }) bool)
var w struct{ «name» int }
func f() {
	for w = range seq {
	}
}`},
		{"arguments of identical instances", `type L[T any] struct{ v []T }
var a L[struct{ «name» int }]
var b L[struct{ «name» int }]
func f() { a = b }`},
		{"spread into a variadic call", `func g(...struct{ «name» int }) {}
var kv []struct{ «name» int }
var o []struct{ «name» int }
func f() {
	g(kv...)
	o = append(o, kv...)
}`},
		{"a constraint that names another", `func has[S ~[]E, E any](S, E) {}
func f() {
	kv := []struct{ «name» int }{{1}}
	has(kv, struct{ «name» int }{1})
}`},
		{"a constraint that names a later one", `func each[E any, S ~[]E](S, func(E)) {}
func f() {
	kv := []struct{ «name» int }{{1}}
	each(kv, func(v struct{ «name» int }) { _ = v.«name» })
}`},
		{"asserted to an interface", `type I interface{ M(struct{ «name» int }) }
type S struct{}
func (S) M(v struct{ «name» int }) {}
func f(x any) { x.(I).M(struct{ «name» int }{1}) }
func g() { f(S{}) }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marked := "package a\n\n" + tc.code + "\n"
			texts := map[string]string{"a_test.go": strings.NewReplacer("«", "", "»", "").Replace(marked)}
			want := map[string]string{"a_test.go": strings.NewReplacer("«name»", "title").Replace(marked)}

			c, root := renaming(t, texts, false)
			path := filepath.Join(root, "a_test.go")
			before, _, _ := strings.Cut(marked, "»")
			where := cursor(t, path, texts["a_test.go"], strings.ReplaceAll(before, "«", ""))

			wantTexts(t, renamed(t, renameAt(t, c, where, "title"), root, texts), want)
		})
	}
}

func TestServe_RenameRefusesAFieldOfAnUnnamedStruct(t *testing.T) {
	for _, tc := range []struct{ name, code, newName, want string }{
		{"taken", "var a struct{ name, title int }", "title", "already"},
		{"taken where values pass", "var a struct{ name int }\ntype N struct{ name int }\n\nfunc (N) title() {}\n\nvar _ = N(a)", "title", "title"},
		{"shadowed by the outer struct", "var a struct {\n\tin\n\ttitle int\n}\n\ntype in struct{ name int }\n\nvar _ = a.name", "title", "title"},
		{"a keyword", "var a struct{ name int }", "func", "keyword"},
		{"blank", "var a struct{ name int }", "_", "identifier"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			texts := map[string]string{"a.go": "package a\n\n" + tc.code + "\n"}
			c, root := renaming(t, texts, false)
			path := filepath.Join(root, "a.go")
			before, _, _ := strings.Cut(texts["a.go"], "name")

			refusal(t, renameAt(t, c, cursor(t, path, texts["a.go"], before), tc.newName), tc.want)
		})
	}
}

// The values pass in a file that only another build has.
func TestServe_RenameFollowsValuesOfAnotherBuild(t *testing.T) {
	texts := map[string]string{
		"a.go":         "package a\n\nvar a struct{ name int }\nvar b struct{ name int }\nvar _ = b.name\n",
		"a_windows.go": "package a\n\nfunc f() { a = b }\n",
	}
	c, root := renaming(t, texts, false)
	path := filepath.Join(root, "a.go")

	got := renamed(t, renameAt(t, c, cursor(t, path, texts["a.go"], "a struct{ na"), "title"), root, texts)
	wantTexts(t, got, replaced(texts, "name", "title", "a.go"))
}

func TestServe_RenameRefusesAFieldThatADependencyShares(t *testing.T) {
	texts := map[string]string{
		"a/go.mod": "module example.com/a\n\ngo 1.24\n\nrequire example.com/x v0.0.0\n\nreplace example.com/x => ../x\n",
		"a/a.go":   "package a\n\nimport \"example.com/x\"\n\nvar v struct{ Name int }\n\nfunc f() { x.Take(v) }\n",
		"x/go.mod": "module example.com/x\n\ngo 1.24\n",
		"x/x.go":   "package x\n\nfunc Take(struct{ Name int }) {}\n",
	}
	root := writeFiles(t, texts)
	c := connect(t)
	c.start(t, filepath.Join(root, "a"))

	path := filepath.Join(root, "a", "a.go")
	refusal(t, renameAt(t, c, cursor(t, path, texts["a/a.go"], "v struct{ Na"), "Title"), "outside the workspace")
}
