package lsp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const goMod = "module example.com/m\n\ngo 1.22\n"

// used is a function with its one use in a nested folder.
func used(t *testing.T) (root, path string) {
	t.Helper()

	root = writeFiles(t, map[string]string{
		"go.mod":     goMod,
		"a.go":       "package a\n\nfunc F() {}\n",
		"sub/x/u.go": "package x\n\nimport \"example.com/m\"\n\nvar _ = a.F\n",
	})

	return root, filepath.Join(root, "a.go")
}

func rename(t *testing.T, from, to string) {
	t.Helper()

	err := os.Rename(from, to)
	if err != nil {
		t.Fatal(err)
	}
}

// eventuallyUses asks until F has n uses, its declaration included.
func (c *client) eventuallyUses(t *testing.T, path string, n int) {
	t.Helper()

	var got []location

	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		r := c.ask(t, "textDocument/references", at(path, 2, 5))
		if r.Error == nil && json.Unmarshal(r.Result, &got) == nil && len(got) == n {
			return
		}
	}

	t.Fatalf("references = %+v, want %d", got, n)
}

func (c *client) changed(t *testing.T, kind int, paths ...string) {
	t.Helper()

	var changes []map[string]any
	for _, path := range paths {
		changes = append(changes, map[string]any{"uri": uriOf(path), "type": kind})
	}

	c.send(t, map[string]any{"method": "workspace/didChangeWatchedFiles", "params": map[string]any{"changes": changes}})
}

const (
	created = 1
	deleted = 3
)

func TestServe_WatchingFollowsAFolderMovedOutAndIn(t *testing.T) {
	root, path := used(t)
	away := filepath.Join(t.TempDir(), "sub")
	c := connect(t)
	c.start(t, root)
	c.eventuallyUses(t, path, 2)

	rename(t, filepath.Join(root, "sub"), away)
	c.eventuallyUses(t, path, 1)

	rename(t, away, filepath.Join(root, "other"))
	c.eventuallyUses(t, path, 2)

	// The folder is watched where it is now.
	rename(t, filepath.Join(root, "other", "x"), filepath.Join(root, "x"))
	c.eventuallyUses(t, path, 2)

	err := os.WriteFile(filepath.Join(root, "x", "v.go"), []byte("package x\n\nimport \"example.com/m\"\n\nvar _ = a.F\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	c.eventuallyUses(t, path, 3)
}

// watchingClient starts a server that leaves watching to its client, and
// returns what it registered.
func watchingClient(t *testing.T, root string, watching map[string]any) (*client, reply) {
	t.Helper()

	watching["dynamicRegistration"] = true
	c := connect(t)
	c.initialize(t, map[string]any{
		"rootUri":      uriOf(root),
		"capabilities": map[string]any{"workspace": map[string]any{"didChangeWatchedFiles": watching}},
	})

	r := c.asked(t, "client/registerCapability")
	c.send(t, map[string]any{"id": r.ID, "result": nil})

	return c, r
}

func TestServe_AClientReportingAFolderReportsWhatIsInIt(t *testing.T) {
	root, path := used(t)
	away := filepath.Join(t.TempDir(), "sub")
	sub := filepath.Join(root, "sub")
	c, r := watchingClient(t, root, map[string]any{})

	// Changes are left to the patterns that name files.
	want := fmt.Sprintf(`{"globPattern":"**/*","kind":%d}`, 1|4)
	if !strings.Contains(string(r.Params), want) {
		t.Errorf("registration %s lacks %s", r.Params, want)
	}

	c.eventuallyUses(t, path, 2)

	rename(t, sub, away)
	c.changed(t, deleted, sub)
	c.eventuallyUses(t, path, 1)

	rename(t, away, sub)
	c.changed(t, created, sub)
	c.eventuallyUses(t, path, 2)
}

func TestServe_AFolderThatHoldsAModuleIsForgottenAndFound(t *testing.T) {
	root := writeFiles(t, map[string]string{
		"deep/m/go.mod": goMod,
		"deep/m/a.go":   "package a\n\nfunc F() {}\n\nvar _ = F\n",
	})
	deep := filepath.Join(root, "deep")
	away := filepath.Join(t.TempDir(), "deep")
	path := filepath.Join(deep, "m", "a.go")

	c, _ := watchingClient(t, root, map[string]any{})
	c.eventuallyUses(t, path, 2)

	rename(t, deep, away)
	c.changed(t, deleted, deep)

	r := c.ask(t, "textDocument/references", at(path, 2, 5))
	if r.Error == nil {
		t.Errorf("a module that is gone is still answered for: %s", r.Result)
	}

	rename(t, away, deep)
	c.changed(t, created, deep)
	c.eventuallyUses(t, path, 2)
}

func TestServe_ARemovedWorkspaceFolderLeavesTheOthersServed(t *testing.T) {
	a := writeFiles(t, map[string]string{"a.go": "package a\n"})
	b, pathB := writeModule(t, "package a\n\nfunc F() {}\n")
	c := connect(t)
	c.initialize(t, map[string]any{
		"workspaceFolders": []any{map[string]any{"uri": uriOf(a)}, map[string]any{"uri": uriOf(b)}},
		"capabilities":     map[string]any{},
	})
	c.eventuallyUses(t, pathB, 1)

	err := os.RemoveAll(a)
	if err != nil {
		t.Fatal(err)
	}

	c.changed(t, deleted, a)
	c.eventuallyUses(t, pathB, 1)
}

// inside is a folder of a module whose go.mod names it wrongly, so that the
// folder's import of a sibling resolves only once go.mod is put right.
func inside(t *testing.T) (root, folder, path string) {
	t.Helper()

	root = writeFiles(t, map[string]string{
		"go.mod":     "module example.com/wrong\n\ngo 1.22\n",
		"a/a.go":     "package a\n\nfunc F() {}\n",
		"sub/b/b.go": "package b\n\nimport \"example.com/m/a\"\n\nvar _ = a.F\n",
	})

	return root, filepath.Join(root, "sub"), filepath.Join(root, "sub", "b", "b.go")
}

func rightGoMod(t *testing.T, root string) {
	t.Helper()

	err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(goMod), 0o644)
	if err != nil {
		t.Fatal(err)
	}
}

func TestServe_WatchesTheModuleFilesAboveAFolder(t *testing.T) {
	for name, capabilities := range map[string]map[string]any{
		"itself":                             {},
		"for a client without relative ones": {"workspace": map[string]any{"didChangeWatchedFiles": map[string]any{"dynamicRegistration": true}}},
	} {
		t.Run(name, func(t *testing.T) {
			root, folder, path := inside(t)
			c := connect(t)
			c.initialize(t, map[string]any{"rootUri": uriOf(folder), "capabilities": capabilities})

			if len(capabilities) > 0 {
				r := c.asked(t, "client/registerCapability")
				c.send(t, map[string]any{"id": r.ID, "result": nil})
			}

			if got := decoded(t, c.ask(t, "textDocument/definition", at(path, 4, 10))); len(got) != 0 {
				t.Fatalf("definition = %+v before go.mod is put right", got)
			}

			rightGoMod(t, root)
			c.eventually(t, path, 4, 10, position{2, 5})
		})
	}
}

func TestServe_AsksAClientForTheModuleFilesAboveItsFolders(t *testing.T) {
	root, folder, _ := inside(t)

	err := os.WriteFile(filepath.Join(root, "go.work"), []byte("go 1.22\n\nuse .\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	c, _ := watchingClient(t, folder, map[string]any{"relativePatternSupport": true})

	above := c.asked(t, "client/registerCapability")
	c.send(t, map[string]any{"id": above.ID, "result": nil})

	var p struct {
		Registrations []struct {
			ID              string `json:"id"`
			RegisterOptions struct {
				Watchers []struct {
					GlobPattern struct {
						BaseURI string `json:"baseUri"`
						Pattern string `json:"pattern"`
					} `json:"globPattern"`
				} `json:"watchers"`
			} `json:"registerOptions"`
		} `json:"registrations"`
	}

	err = json.Unmarshal(above.Params, &p)
	if err != nil || len(p.Registrations) != 1 {
		t.Fatalf("registration %s: %v", above.Params, err)
	}

	var got []string
	for _, w := range p.Registrations[0].RegisterOptions.Watchers {
		got = append(got, w.GlobPattern.BaseURI+" "+w.GlobPattern.Pattern)
	}

	want := []string{uriOf(root) + " {go.mod,go.sum}", uriOf(root) + " {go.work,go.work.sum}"}
	if !slices.Equal(got, want) {
		t.Errorf("watchers = %q, want %q", got, want)
	}

	// With the folder gone, so is what was asked for above it.
	c.send(t, map[string]any{"method": "workspace/didChangeWorkspaceFolders", "params": map[string]any{
		"event": map[string]any{"added": []any{}, "removed": []any{map[string]any{"uri": uriOf(folder)}}},
	}})

	r := c.asked(t, "client/unregisterCapability")
	if !strings.Contains(string(r.Params), p.Registrations[0].ID) {
		t.Errorf("unregistered %s, registered %s", r.Params, p.Registrations[0].ID)
	}

	c.send(t, map[string]any{"id": r.ID, "result": nil})
}
