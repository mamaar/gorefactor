package lsp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestServe_FilesThatAreNotGoDoNotHoldUpDiagnostics(t *testing.T) {
	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": "package a\n", ".git/objects/ab/x": ""})
	path := filepath.Join(root, "a.go")
	c := watchingEditor(t, root)

	c.didOpen(t, path, "package a\n")
	c.publishedFor(t, path, clean)

	// One every 100 ms, which is less than it takes to settle.
	var events []map[string]any

	for _, name := range []string{"x.o", ".git/objects/ab"} {
		events = append(events, map[string]any{"uri": uriOf(filepath.Join(root, name)), "type": created})
	}

	stop, stopped := make(chan struct{}), make(chan struct{})

	go func() {
		defer close(stopped)

		for range 100 {
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
			}

			err := writeMessage(c.in, map[string]any{
				"method": "workspace/didChangeWatchedFiles", "params": map[string]any{"changes": events},
			})
			if err != nil {
				return
			}
		}
	}()

	// A change of the text must be published while the files keep coming.
	c.send(t, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
		"textDocument":   map[string]any{"uri": uriOf(path), "version": 2},
		"contentChanges": []map[string]any{{"text": "package a\n\nvar x int = \"\"\n"}},
	}})

	c.publishedFor(t, path, mentions("cannot use"))

	select {
	case <-stopped:
		t.Error("published only once the files stopped coming")
	default:
	}

	close(stop)
	<-stopped
}

func TestServe_ANewFileThatIsNotGoDoesNotEndAPull(t *testing.T) {
	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": "package a\n", "x.log": ""})
	c := connect(t)
	c.start(t, root)

	c.send(t, map[string]any{"id": 100, "method": "textDocument/diagnostic", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(filepath.Join(root, "a.go"))},
	}})
	c.changed(t, created, filepath.Join(root, "x.log"))

	r := c.receive(t)
	if r.ID != 100 || r.Error != nil {
		t.Errorf("reply %d: %v", r.ID, r.Error)
	}
}

func TestServe_OffersPullsOnlyToAClientThatTakesNoPushes(t *testing.T) {
	for name, pushes := range map[string]bool{"takes pushes": true, "takes none": false} {
		textDocument := map[string]any{}
		if pushes {
			textDocument["publishDiagnostics"] = map[string]any{}
		}

		r := connect(t).ask(t, "initialize", map[string]any{"capabilities": map[string]any{"textDocument": textDocument}})

		_, offered := result[struct {
			Capabilities map[string]any `json:"capabilities"`
		}](t, r).Capabilities["diagnosticProvider"]
		if offered == pushes {
			t.Errorf("%s: diagnosticProvider offered: %v", name, offered)
		}
	}
}

func TestServe_WhyAPackageCannotBeImportedFollowsItsText(t *testing.T) {
	const declared = "package b\n\nvar V = 1\n"

	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": importsB, "b/b.go": declared})
	path, imported := filepath.Join(root, "a.go"), filepath.Join(root, "b/b.go")
	c := editor(t, root)

	c.didOpen(t, imported, declared)
	c.didOpen(t, path, importsB)
	c.publishedFor(t, path, clean)

	for _, clause := range []string{"packag", "pakage"} {
		c.change(t, imported, clause+" b\n")
		c.publishedFor(t, path, mentions("found "+clause))
	}
}
