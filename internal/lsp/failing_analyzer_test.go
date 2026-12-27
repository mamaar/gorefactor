package lsp

import (
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/navigation"
)

func TestServe_AnAnalyzerThatPanicsDoesNotHideWhatOthersFind(t *testing.T) {
	const (
		source = "package a\n\nfunc F() {\n\treturn\n\tprintln()\n}\n"
		found  = "4:1-4:10 2 unreachable: unreachable code (govet unreachable)"
	)

	list := navigation.PackageAnalyzers
	panics := &analysis.Analyzer{Name: "panics", Doc: "panics", Run: func(*analysis.Pass) (any, error) { panic("boom") }}
	navigation.PackageAnalyzers = slices.Concat([]*analysis.Analyzer{panics}, list)

	t.Cleanup(func() { navigation.PackageAnalyzers = list })

	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": source})
	path := filepath.Join(root, "a.go")

	t.Run("pulled", func(t *testing.T) {
		c := connect(t)
		c.start(t, root)

		r := c.ask(t, "textDocument/diagnostic", map[string]any{"textDocument": map[string]any{"uri": uriOf(path)}})
		wantLines(t, result[report](t, r).Items, found)
	})

	t.Run("pushed", func(t *testing.T) {
		c := editor(t, root)
		c.didOpen(t, path, source)
		c.publishedFor(t, path, mentions(found))
	})
}
