package lsp

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestServe_GeneratingChecksThePackagesThatUseTheType(t *testing.T) {
	const user = "package b\n\nimport \"example.com/a\"\n\n"

	for _, tc := range []struct {
		name, kind, src, other, uses string
	}{
		{
			"a field, with a literal without keys", "quickfix.declare",
			"type T struct{ A int }\n\nfunc f(t T) int { return t.|size }\n", "b/b.go", user + "var _ = a.T{1}\n",
		},
		{
			"a method that makes a selector ambiguous", "quickfix.declare",
			"type T struct{}\n\nfunc f(t T) { t.|Close() }\n", "b/b.go",
			user + "type c struct{}\n\nfunc (c) Close(int) {}\n\ntype both struct {\n\ta.T\n\tc\n}\n\nfunc f(v both) { v.Close(1) }\n",
		},
		{
			"tags, with a conversion to the struct without them", "refactor.rewrite.addTags",
			"type |T struct{ A int }\n", "b/b.go", user + "var _ struct{ A int } = a.T{}\n",
		},
		{
			"a field, with an external test", "quickfix.declare",
			"type T struct{ A int }\n\nfunc f(t T) int { return t.|size }\n", "a_test.go",
			"package a_test\n\nimport \"example.com/a\"\n\nvar _ = a.T{1}\n",
		},
		{
			"a function, with an external test that needs its type", "quickfix.declare",
			"var V = |load()\n", "a_test.go", "package a_test\n\nimport \"example.com/a\"\n\nvar _ int = a.V\n",
		},
		{
			"a variable, with a package that needs its type", "quickfix.declare",
			"var W = |limit + 1\n", "b/b.go", user + "var _ string = a.W\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, within := markedSelection(t, "package a\n\n"+tc.src)
			root := writeFiles(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text, tc.other: tc.uses})
			c := generateClient(t, root)

			actions := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within)

			i := slices.IndexFunc(actions, func(a codeAction) bool { return a.Kind == tc.kind })
			if i < 0 {
				t.Fatalf("offered %v", titles(actions))
			}

			r := c.ask(t, "codeAction/resolve", actions[i])
			if r.Error == nil || !strings.Contains(r.Error.Message, "would not compile") {
				t.Errorf("resolve = %+v %s", r.Error, r.Result)
			}
		})
	}
}
