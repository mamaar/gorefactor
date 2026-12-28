package lsp

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestServe_GeneratingHeedsFilesTheBuildLeavesOut(t *testing.T) {
	const windows = "l_windows.go"

	for _, tc := range []struct {
		name, kind, src, other string
		refused                bool
	}{
		{"a function", "quickfix.declare", "func f() { println(|load(\"a\")) }\n", "func load(s string) int { return 1 }\n", true},
		{
			"a method of an interface", "quickfix.stubMethods", "import \"fmt\"\n\ntype T struct{}\n\nvar _ fmt.Stringer = |&T{}\n",
			"func (t *T) String() string { return \"\" }\n", true,
		},
		{"a method", "quickfix.declare", "type T struct{}\n\nfunc f(t T) { t.|Close() }\n", "func (T) Close() {}\n", true},
		{"a field with the name of a method", "quickfix.declare", "type T struct{}\n\nfunc f(t T) int { return t.|size }\n", "func (T) size() int { return 0 }\n", true},
		{"a variable outside a function", "quickfix.declare", "var n int = |limit\n", "const limit = 1\n", true},
		{"a test", "source.addTest", "func |F() {}\n", "func TestF() {}\n", true},
		{"a method of the same name on another type", "quickfix.declare", "type T struct{}\n\nfunc f(t T) { t.|Close() }\n", "type U struct{}\n\nfunc (U) Close() {}\n", false},
		{"another package of the folder", "quickfix.declare", "func f() { |load() }\n", "//other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, within := markedSelection(t, "package a\n\n"+tc.src)

			other := "package a\n\n" + tc.other
			if tc.other == "//other" {
				other = "//go:build ignore\n\npackage main\n\nfunc load() {}\n"
			}

			root := writeFiles(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text, windows: other})
			c := generateClient(t, root)

			actions := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within)

			i := slices.IndexFunc(actions, func(a codeAction) bool { return a.Kind == tc.kind })
			if i < 0 {
				t.Fatalf("offered %v", titles(actions))
			}

			r := c.ask(t, "codeAction/resolve", actions[i])

			switch {
			case !tc.refused:
				if r.Error != nil {
					t.Errorf("refused: %s", r.Error.Message)
				}
			case r.Error == nil || !strings.Contains(r.Error.Message, windows):
				t.Errorf("resolve = %+v %s", r.Error, r.Result)
			}
		})
	}

	t.Run("files that no configuration builds together", func(t *testing.T) {
		text, within := markedSelection(t, "package a\n\ntype T struct{}\n\nfunc f(t T) { t.|Close() }\n")
		root := writeFiles(t, map[string]string{
			"go.mod": "module example.com/a\n\ngo 1.24\n", "t_linux.go": text,
			"t_windows.go": "package a\n\ntype T struct{}\n\nfunc (T) Close() {}\n",
		})
		c := generateClient(t, root)

		for _, a := range refactorActionsAt(t, c, filepath.Join(root, "t_linux.go"), within) {
			if a.Kind == "quickfix.declare" {
				result[codeAction](t, c.ask(t, "codeAction/resolve", a))
				return
			}
		}

		t.Fatal("not offered")
	})
}
