package lsp

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

const signatureTexts = "package a\n\nimport \"time\"\n\ntype T struct{ n int }\n\nfunc (t *T) Do(a int, b string, c ...bool) (n int) { return a + len(b) + t.n }\n\n" +
	"func use(t *T, d time.Duration) int { return t.Do(1, \"x\", true) + t.Do(2, \"y\") }\n"

func TestServe_PrepareRenameOnFuncGivesTheSignature(t *testing.T) {
	for _, tc := range []struct {
		name, src, placeholder string
		want                   span
	}{
		{
			"a method", signatureTexts, "func (t *T) Do(a int, b string, c ...bool) (n int)",
			span{position{6, 0}, position{6, 50}},
		},
		{
			"one over lines", "package a\n\nfunc f(\n\ta struct {\n\t\tx int\n\t\ty int\n\t},\n\tb int,\n) {\n}\n",
			"func f(a struct {x int; y int}, b int)",
			span{position{2, 0}, position{8, 1}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, root := renaming(t, map[string]string{"a.go": tc.src}, true)
			path := filepath.Join(root, "a.go")

			r := c.ask(t, "textDocument/prepareRename", cursor(t, path, tc.src, "\nfu"))

			var got struct {
				Range       span   `json:"range"`
				Placeholder string `json:"placeholder"`
			}

			err := json.Unmarshal(r.Result, &got)
			if err != nil || got.Placeholder != tc.placeholder || got.Range != tc.want {
				t.Errorf("%s %v %v", r.Result, r.Error, err)
			}
		})
	}
}

func TestServe_RenameOnFuncEditsTheSignature(t *testing.T) {
	const src = "package a\n\ntype N int\n\nvar limit = 1\n\nfunc f(a int, b string) int { return a + limit }\n\nvar _ = f(1, \"x\")\n"

	for _, tc := range []struct {
		name, signature string
		want            []string
	}{
		{"a parameter is removed", "func f(a int) int", []string{"func f(a int) int {", "f(1)"}},
		{"parameters change places", "func f(b string, a int) int", []string{"func f(b string, a int) int {", `f("x", 1)`}},
		{"a number is added first", "func f(n int, a int, b string) int", []string{"func f(n int, a int, b string) int {", `f(0, 1, "x")`}},
		{"a string is added", "func f(a int, s string, b string) int", []string{`f(1, "", "x")`}},
		{"a named number is added", "func f(a int, b string, n N) int", []string{`f(1, "x", 0)`}},
		{"a pointer is added", "func f(a int, b string, p *N) int", []string{`f(1, "x", nil)`}},
		{"an interface is added", "func f(a int, b string, p any) int", []string{`f(1, "x", nil)`}},
		{"a struct is added", "func f(a int, b string, s struct{ x int }) int", []string{"s struct{ x int }) int", `f(1, "x", struct{ x int }{})`}},
		{"a variadic is added", "func f(a int, b string, rest ...int) int", []string{"rest ...int) int", `f(1, "x")`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			texts := map[string]string{"a.go": src}
			c, root := renaming(t, texts, true)
			path := filepath.Join(root, "a.go")

			got := renamed(t, renameAt(t, c, cursor(t, path, src, "\nfunc"), tc.signature), root, texts)

			for _, want := range tc.want {
				if !strings.Contains(got["a.go"], want) {
					t.Errorf("no %q in %q", want, got["a.go"])
				}
			}
		})
	}
}

func TestServe_RenameOnFuncRefuses(t *testing.T) {
	const src = "package a\n\nimport \"fmt\"\n\nvar limit = 1\n\ntype T struct{}\n\nfunc (t T) f(a int, b string) int { return a + limit + len(b) }\n\n" +
		"func g[K any](k K) {}\n\nfunc h(int, string) {}\n\nfunc i(a, b int) {}\n\nvar _ = i\n\nfunc (T) String() string { return fmt.Sprint() }\n\n" +
		"var _ = T.f(T{}, 1, \"\")\n\nfunc main2() {}\n\nfunc j(a int /* why */) {}\n\nfunc init() {}\n"

	for _, tc := range []struct{ before, signature, want string }{
		{"\nfunc", "func (t T) e(a int, b string) int", "name"},
		{"\nfunc", "func (u T) f(a int, b string) int", "receiver"},
		{"\nfunc", "func (t *T) f(a int, b string) int", "receiver"},
		{"\nfunc", "func (t T) f[K any](a int, b string) int", "type parameters"},
		{"\nfunc", "func (t T) f(x int, b string) int", "renamed"},
		{"\nfunc", "func (t T) f(a int64, b string) int", "type of a"},
		{"\nfunc", "func (t T) f(a int, b string) int64", "results"},
		{"\nfunc", "func (t T) f(b string, a int, c bool) int", "one at a time"},
		{"\nfunc", "func (t T) f(a int, b string, c bool, d bool) int", "one at a time"},
		{"\nfunc", "func (t T) f(a int, b string, limit int) int", "already uses limit"},
		{"\nfunc", "func (t T) f(a int, b string, c Missing) int", "Missing"},
		{"\nfunc", "func (t T) f(b string) int", "f"},
		{"\nfunc", "func (t T) f(a int, b string) int", "already the signature"},
		{"\nfunc", "func (t T) f(a int, b string) int {}", "signature"},
		{"\nfunc", "Do", "signature"},
		{"\nfunc (t T) f(a int, b string) int { return a + limit + len(b) }\n\nfunc", "func g[K any](k K, n int)", "type parameters"},
		{"func h(int, string) {}", "", ""},
	} {
		if tc.want == "" {
			continue
		}

		t.Run(tc.signature, func(t *testing.T) {
			c, root := renaming(t, map[string]string{"a.go": src}, true)
			refusal(t, renameAt(t, c, cursor(t, filepath.Join(root, "a.go"), src, tc.before), tc.signature), tc.want)
		})
	}

	for _, tc := range []struct{ declaration, signature, want string }{
		{"func h(", "func h(int, string, c bool)", "without a name"},
		{"func i(", "func i(b, a int)", "func value"},
		{"func (T) String", "func (T) String(n int) string", "String"},
		{"func j(", "func j(a int, b int)", "comment"},
		{"func init", "func init(a int)", "init"},
	} {
		t.Run(tc.signature, func(t *testing.T) {
			c, root := renaming(t, map[string]string{"a.go": src}, true)
			where := cursor(t, filepath.Join(root, "a.go"), src, src[:strings.Index(src, tc.declaration)+2])
			refusal(t, renameAt(t, c, where, tc.signature), tc.want)
		})
	}

	t.Run("a type with a generic receiver", func(t *testing.T) {
		const generic = "package a\n\ntype G[K any] struct{}\n\nfunc (G[K]) f() {}\n"
		c, root := renaming(t, map[string]string{"a.go": generic}, true)
		where := cursor(t, filepath.Join(root, "a.go"), generic, "\nfunc")
		refusal(t, c.ask(t, "textDocument/prepareRename", where), "type parameters")
	})
}
