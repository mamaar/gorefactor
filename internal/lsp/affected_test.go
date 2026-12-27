package lsp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// watchingEditor is editor for a client that tells of changed files itself.
func watchingEditor(t *testing.T, root string) *client {
	t.Helper()

	c := connect(t)
	c.initialize(t, map[string]any{
		"rootUri": uriOf(root),
		"capabilities": map[string]any{
			"textDocument": map[string]any{"publishDiagnostics": map[string]any{}},
			"workspace":    map[string]any{"didChangeWatchedFiles": map[string]any{"dynamicRegistration": true}},
		},
	})
	c.send(t, map[string]any{"method": "initialized", "params": map[string]any{}})

	return c
}

// marker is a package with a finding, which is published after all that compiles.
const marker = "package zz\n\nimport \"errors\"\n\nvar Err = errors.New(\"Bad.\")\n"

// settled returns once the server has nothing left to diagnose: it opens the
// marker, whose path sorts after those of the other documents. n tells the
// calls of a test apart.
func (c *client) settled(t *testing.T, root string, n int) {
	t.Helper()

	path := filepath.Join(root, "zz/zz.go")
	c.didOpen(t, path, strings.Repeat("\n", n)+marker)
	c.publishedFor(t, path, func(p published) bool {
		return len(p.Diagnostics) > 0 && p.Diagnostics[0].Range.Start.Line == 4+n
	})
}

const importsB = "package a\n\nimport \"example.com/a/b\"\n\nvar _ = b.V\n"

func TestServe_DeletingAnImportedPackageShowsInItsOpenImporter(t *testing.T) {
	for name, start := range map[string]func(*testing.T, string) *client{"client watches": watchingEditor, "server watches": editor} {
		t.Run(name, func(t *testing.T) {
			root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": importsB, "b/b.go": "package b\n\nvar V = 1\n", "zz/zz.go": marker})
			path, imported := filepath.Join(root, "a.go"), filepath.Join(root, "b/b.go")
			c := start(t, root)

			c.didOpen(t, path, importsB)
			c.publishedFor(t, path, clean)
			c.settled(t, root, 0)

			err := os.Remove(imported)
			if err != nil {
				t.Fatal(err)
			}

			c.changed(t, deleted, imported)
			c.publishedFor(t, path, mentions("example.com/a/b"))
		})
	}
}

func TestServe_AnImportedPackageThatStopsParsingShowsInItsOpenImporter(t *testing.T) {
	const declared = "package b\n\nvar V = 1\n"

	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": importsB, "b/b.go": declared, "zz/zz.go": marker})
	path, imported := filepath.Join(root, "a.go"), filepath.Join(root, "b/b.go")
	c := editor(t, root)

	c.didOpen(t, imported, declared)
	c.didOpen(t, path, importsB)
	c.publishedFor(t, path, clean)
	c.settled(t, root, 0)

	c.change(t, imported, "packag b\n")
	c.publishedFor(t, path, mentions("example.com/a/b"))
	c.settled(t, root, 1)

	c.change(t, imported, declared)
	c.publishedFor(t, path, clean)
}

func TestServe_ARenameShowsInAnOpenExternalTest(t *testing.T) {
	const (
		declared = "package b\n\nvar V = 1\n"
		test     = "package a_test\n\nimport \"example.com/a/b\"\n\nvar _ = b.V\n"
	)

	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": "package a\n", "a_test.go": test, "b/b.go": declared, "zz/zz.go": marker})
	path, imported := filepath.Join(root, "a_test.go"), filepath.Join(root, "b/b.go")
	c := editor(t, root)

	c.didOpen(t, imported, declared)
	c.didOpen(t, path, test)
	c.publishedFor(t, path, clean)
	c.settled(t, root, 0)

	c.change(t, imported, "package b\n\nvar W = 1\n")
	c.publishedFor(t, path, mentions("undefined: b.V"))
}
