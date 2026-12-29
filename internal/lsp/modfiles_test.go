package lsp

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/mod/module"
	"golang.org/x/mod/zip"
	"io"
	"log/slog"
	"os/exec"
	"time"
)

// moduleProxy serves the modules example.com/dep and example.com/other from the
// local host, makes them all that the go command can reach, and counts what it
// is asked for.
func moduleProxy(t *testing.T) *atomic.Int64 {
	t.Helper()

	proxy := t.TempDir()

	for path, source := range map[string]string{
		"example.com/dep":   "// Package dep does.\npackage dep\n\nfunc D[T any](v T) T { return v }\n",
		"example.com/other": "package other\n\nfunc O() {}\n",
	} {
		source := writeTree(t, map[string]string{"go.mod": "module " + path + "\n\ngo 1.22\n", "x.go": source})

		var archive bytes.Buffer

		err := zip.CreateFromDir(&archive, module.Version{Path: path, Version: "v1.0.0"}, source)
		if err != nil {
			t.Fatal(err)
		}

		at := filepath.Join(proxy, filepath.FromSlash(path), "@v")
		write(t, filepath.Join(at, "list"), "v1.0.0\n")
		write(t, filepath.Join(at, "v1.0.0.info"), `{"Version":"v1.0.0"}`)
		write(t, filepath.Join(at, "v1.0.0.mod"), "module "+path+"\n\ngo 1.22\n")
		write(t, filepath.Join(at, "v1.0.0.zip"), archive.String())
	}

	var asked atomic.Int64

	files := http.FileServer(http.Dir(proxy))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	cache := t.TempDir()
	// The module cache is read-only, which TempDir cannot remove.
	t.Cleanup(func() {
		_ = filepath.WalkDir(cache, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(path, 0o755)
			}

			return nil
		})
	})

	for name, value := range map[string]string{
		"GOPROXY": server.URL, "GOSUMDB": "off", "GOMODCACHE": cache, "GOFLAGS": "-modcacherw",
		"GONOPROXY": "none", "GONOSUMDB": "none", "GOPRIVATE": "none", "GOWORK": "",
	} {
		t.Setenv(name, value)
	}

	return &asked
}

// moduleEditor starts a server on root for a client that applies edits and creates files.
func moduleEditor(t *testing.T, root string, more ...map[string]any) *client {
	t.Helper()

	workspace := map[string]any{
		"applyEdit":     true,
		"workspaceEdit": map[string]any{"documentChanges": true, "resourceOperations": []string{"create"}},
	}
	if len(more) > 0 {
		workspace = more[0]
	}

	c := connect(t)
	c.initialize(t, map[string]any{
		"rootUri": uriOf(root),
		"capabilities": map[string]any{
			"textDocument": map[string]any{
				"publishDiagnostics": map[string]any{"versionSupport": true},
				"hover":              map[string]any{"contentFormat": []string{"markdown"}},
			},
			"workspace": workspace,
		},
	})

	return c
}

func (c *client) openText(t *testing.T, path, language, text string) {
	t.Helper()
	c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path), "languageId": language, "version": 1, "text": text},
	}})
}

func read(t *testing.T, path string) string {
	t.Helper()

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(content)
}

func replied[T any](t *testing.T, r reply) T {
	t.Helper()

	if r.Error != nil {
		t.Fatal(r.Error)
	}

	var out T

	err := json.Unmarshal(r.Result, &out)
	if err != nil {
		t.Fatal(err)
	}

	return out
}

type offeredAction struct {
	Title   string   `json:"title"`
	Kind    string   `json:"kind"`
	Command *command `json:"command"`
}

func (c *client) actionsAt(t *testing.T, path string, at span, only ...string) []offeredAction {
	t.Helper()

	return replied[[]offeredAction](t, c.ask(t, "textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
		"range":        at,
		"context":      map[string]any{"diagnostics": []any{}, "only": only},
	}))
}

func pick(t *testing.T, actions []offeredAction, title string) offeredAction {
	t.Helper()

	i := slices.IndexFunc(actions, func(a offeredAction) bool { return a.Title == title })
	if i < 0 {
		t.Fatalf("no action %q in %+v", title, actions)
	}

	return actions[i]
}

type appliedEdit struct {
	Edit struct {
		DocumentChanges []struct {
			Kind         string `json:"kind"`
			URI          string `json:"uri"`
			TextDocument struct {
				URI     string `json:"uri"`
				Version *int   `json:"version"`
			} `json:"textDocument"`
			Edits []textEdit `json:"edits"`
		} `json:"documentChanges"`
	} `json:"edit"`
}

// run picks a: it returns the edit the server asks the client to apply, if any,
// and the reply to the command.
func (c *client) run(t *testing.T, a offeredAction) (*appliedEdit, reply) {
	t.Helper()

	if a.Command == nil {
		t.Fatalf("%q has no command", a.Title)
	}

	c.lastID++
	c.send(t, map[string]any{"id": c.lastID, "method": "workspace/executeCommand", "params": a.Command})

	var edit *appliedEdit

	for {
		r := c.receive(t)

		switch r.Method {
		case "workspace/applyEdit":
			edit = &appliedEdit{}

			err := json.Unmarshal(r.Params, edit)
			if err != nil {
				t.Fatal(err)
			}

			c.send(t, map[string]any{"id": r.ID, "result": map[string]any{"applied": true}})
		case "":
			return edit, r
		}
	}
}

// after is the text of the file at path, which is text, once edit is applied,
// and whether edit creates it.
func (a *appliedEdit) after(t *testing.T, path, text string) (string, bool) {
	t.Helper()

	created := false

	for _, d := range a.Edit.DocumentChanges {
		switch {
		case d.Kind == "create" && d.URI == uriOf(path):
			created = true
		case d.TextDocument.URI == uriOf(path):
			text = edited(t, utf16Encoding, text, d.Edits)
		}
	}

	return text, created
}

const requiresDep = "module example.com/a\n\ngo 1.22\n\nrequire example.com/dep v1.0.0\n"

const usesDep = "package a\n\nimport \"example.com/dep\"\n\nvar _ = dep.D[int]\n"

func TestServe_ModuleFilesNeverReachTheNetworkUnasked(t *testing.T) {
	asked := moduleProxy(t)
	root := writeTree(t, map[string]string{"go.mod": requiresDep, "a.go": usesDep})
	mod := filepath.Join(root, "go.mod")

	c := moduleEditor(t, root)
	c.openText(t, mod, "gomod", requiresDep)

	p := c.publishedFor(t, mod, func(p published) bool { return !clean(p) })
	contains(t, "diagnostics", strings.Join(lines(p.Diagnostics), "\n"), "4:", "example.com/dep")

	c.ask(t, "textDocument/hover", at(mod, 4, 10))
	c.ask(t, "textDocument/documentLink", map[string]any{"textDocument": map[string]any{"uri": uriOf(mod)}})
	c.actionsAt(t, mod, span{End: position{Line: 4}})
	c.actionsAt(t, filepath.Join(root, "a.go"), span{End: position{Line: 4}})

	if n := asked.Load(); n != 0 {
		t.Errorf("the proxy was asked %d times", n)
	}

	if read(t, mod) != requiresDep {
		t.Error("go.mod was written")
	}

	_, err := os.Stat(filepath.Join(root, "go.sum"))
	if err == nil {
		t.Error("go.sum was written")
	}
}

// GOPROXY=off alone does not hold for GOPRIVATE modules.
func TestServe_PrivateModulesAreNotFetchedUnasked(t *testing.T) {
	moduleProxy(t)
	t.Setenv("GOPRIVATE", "127.0.0.1")
	t.Setenv("GONOPROXY", "")

	text := "module example.com/a\n\ngo 1.22\n\nrequire 127.0.0.1/dep v1.0.0\n"
	hash := " h1:" + strings.Repeat("A", 43) + "=\n"
	root := writeTree(t, map[string]string{
		"go.mod": text, "go.sum": "127.0.0.1/dep v1.0.0" + hash + "127.0.0.1/dep v1.0.0/go.mod" + hash,
		"a.go": "package a\n\nimport _ \"127.0.0.1/dep\"\n",
	})
	mod := filepath.Join(root, "go.mod")

	c := moduleEditor(t, root)
	c.openText(t, mod, "go.mod", text)

	p := c.publishedFor(t, mod, func(p published) bool { return !clean(p) })
	contains(t, "diagnostics", strings.Join(lines(p.Diagnostics), "\n"), "GOPROXY=off")
}

func TestServe_UnsavedGoModHasSyntaxErrorsAndIsFormatted(t *testing.T) {
	moduleProxy(t)

	text := "module example.com/a\n\ngo 1.22\n"
	root := writeTree(t, map[string]string{"go.mod": text, "a.go": "package a\n"})
	mod := filepath.Join(root, "go.mod")

	c := moduleEditor(t, root)
	c.openText(t, mod, "go.mod", text)

	c.change(t, mod, text+"\nrequire example.com/dep\n")
	p := c.publishedFor(t, mod, func(p published) bool { return !clean(p) })
	contains(t, "diagnostics", strings.Join(lines(p.Diagnostics), "\n"), "4:0-4:", "1 syntax")

	if edits := formattingOf(t, c, mod); len(edits) != 0 {
		t.Errorf("a file with a syntax error was formatted: %+v", edits)
	}

	messy := "module   example.com/a\ngo 1.22\n// 😀\nrequire (\nexample.com/dep    v1.0.0\n)\n"
	c.change(t, mod, messy)

	got := edited(t, utf16Encoding, messy, formattingOf(t, c, mod))
	if want := "module example.com/a\n\ngo 1.22\n\n// 😀\nrequire (\n\texample.com/dep v1.0.0\n)\n"; got != want {
		t.Errorf("formatted = %q, want %q", got, want)
	}

	if read(t, mod) != text {
		t.Error("go.mod was written")
	}
}

func TestServe_GoFeaturesLeaveModuleFilesAlone(t *testing.T) {
	moduleProxy(t)

	text := "module   example.com/a\n\ngo 1.22\n"
	root := writeTree(t, map[string]string{"go.mod": text, "a.go": "package a\n"})

	for _, name := range []string{"go.mod", "go.sum", "go.work"} {
		path := filepath.Join(root, name)
		c := moduleEditor(t, root)
		c.openText(t, path, name, text)

		for _, method := range []string{
			"textDocument/completion", "textDocument/definition", "textDocument/references",
			"textDocument/documentSymbol", "textDocument/prepareRename", "textDocument/rangeFormatting",
		} {
			r := c.ask(t, method, at(path, 0, 2))
			if got := string(r.Result); r.Error != nil || got != "null" {
				t.Errorf("%s on %s = %s %v", method, name, got, r.Error)
			}
		}

		r := c.ask(t, "textDocument/rename", map[string]any{
			"textDocument": map[string]any{"uri": uriOf(path)}, "position": position{0, 2}, "newName": "x",
		})
		if string(r.Result) != "null" {
			t.Errorf("rename on %s = %s %v", name, r.Result, r.Error)
		}

		if got := c.actionsAt(t, path, span{}, organizeImports, sourceFixAll); len(got) != 0 {
			t.Errorf("actions on %s = %+v", name, got)
		}
	}
}

func TestServe_HoverAndLinksOfRequirements(t *testing.T) {
	moduleProxy(t)

	text := "module example.com/a\n\ngo 1.22\n\nrequire example.com/dep v1.0.0 // 😀\n"
	root := writeTree(t, map[string]string{"go.mod": text, "a.go": usesDep})
	mod := filepath.Join(root, "go.mod")

	c := moduleEditor(t, root)
	c.openText(t, mod, "go.mod", text)

	got := replied[hover](t, c.ask(t, "textDocument/hover", at(mod, 4, 14)))
	contains(t, "hover", got.Contents.Value, "example.com/dep", "v1.0.0", "https://pkg.go.dev/mod/example.com/dep@v1.0.0")

	links := replied[[]documentLink](t, c.ask(t, "textDocument/documentLink",
		map[string]any{"textDocument": map[string]any{"uri": uriOf(mod)}}))

	want := []documentLink{{
		Range: span{Start: position{4, 8}, End: position{4, 23}}, Target: "https://pkg.go.dev/mod/example.com/dep@v1.0.0",
	}}
	if !slices.Equal(links, want) {
		t.Errorf("links = %+v, want %+v", links, want)
	}
}

func TestServe_LinksAndHoverFollowReplacementsAndUses(t *testing.T) {
	moduleProxy(t)

	text := "module example.com/a\n\ngo 1.22\n\nrequire example.com/dep v1.0.0\n\nreplace example.com/dep => example.com/other v1.0.0\n"
	work := "go 1.22\n\nuse ./.\n"
	root := writeTree(t, map[string]string{"go.mod": text, "go.work": work, "a.go": "package a\n"})
	mod, path := filepath.Join(root, "go.mod"), filepath.Join(root, "go.work")

	c := moduleEditor(t, root)

	links := replied[[]documentLink](t, c.ask(t, "textDocument/documentLink",
		map[string]any{"textDocument": map[string]any{"uri": uriOf(mod)}}))
	if len(links) != 1 || links[0].Target != "https://pkg.go.dev/mod/example.com/other@v1.0.0" {
		t.Errorf("links = %+v", links)
	}

	got := replied[hover](t, c.ask(t, "textDocument/hover", at(path, 2, 5)))
	contains(t, "hover", got.Contents.Value, "example.com/a")
}

func TestServe_TidyComesBackAsEdits(t *testing.T) {
	asked := moduleProxy(t)

	text := "module example.com/a/nested\n\ngo 1.22\n"
	root := writeTree(t, map[string]string{
		"go.mod": "module example.com/a\n\ngo 1.22\n", "a.go": "package a\n",
		"nested/go.mod": text, "nested/a.go": "package a\n", "nested/a_test.go": "package a\n",
	})
	mod, sum := filepath.Join(root, "nested", "go.mod"), filepath.Join(root, "nested", "go.sum")

	c := moduleEditor(t, root)
	c.openText(t, mod, "go.mod", text)
	// The import is in the unsaved text of a test only.
	c.didOpen(t, filepath.Join(root, "nested", "a_test.go"), "package a\n\nimport _ \"example.com/dep\"\n")

	edit, r := c.run(t, pick(t, c.actionsAt(t, mod, span{}), "Run go mod tidy"))
	if r.Error != nil || edit == nil {
		t.Fatalf("edit %+v, error %v", edit, r.Error)
	}

	got, _ := edit.after(t, mod, text)
	contains(t, "go.mod", got, "require example.com/dep v1.0.0\n")

	got, created := edit.after(t, sum, "")
	if !created {
		t.Error("go.sum is not created")
	}

	contains(t, "go.sum", got, "example.com/dep v1.0.0 h1:")

	if read(t, mod) != text {
		t.Error("go.mod was written")
	}

	_, err := os.Stat(sum)
	if err == nil {
		t.Error("go.sum was written")
	}

	if asked.Load() == 0 {
		t.Error("the proxy was not asked")
	}
}

func TestServe_TidyNeedsAClientThatCreatesGoSum(t *testing.T) {
	moduleProxy(t)

	text := "module example.com/a\n\ngo 1.22\n"
	root := writeTree(t, map[string]string{"go.mod": text, "a.go": usesDep})

	c := moduleEditor(t, root, map[string]any{"applyEdit": true})

	edit, r := c.run(t, pick(t, c.actionsAt(t, filepath.Join(root, "go.mod"), span{}), "Run go mod tidy"))
	if edit != nil || r.Error == nil || !strings.Contains(r.Error.Message, "go.sum") {
		t.Errorf("edit %+v, error %v", edit, r.Error)
	}
}

func TestServe_MissingRequirementIsAdded(t *testing.T) {
	moduleProxy(t)

	text := requiresDep
	source := "package a\n\nimport (\n\t\"example.com/dep\"\n\t\"example.com/other\"\n)\n\nvar _, _ = dep.D[int], other.O\n"
	root := writeTree(t, map[string]string{"go.mod": text, "go.sum": "", "a.go": source})
	mod, sum, file := filepath.Join(root, "go.mod"), filepath.Join(root, "go.sum"), filepath.Join(root, "a.go")

	for _, at := range []struct {
		path string
		line int
	}{{file, 4}, {mod, 0}} {
		c := moduleEditor(t, root)
		c.openText(t, mod, "go.mod", text)
		p := c.publishedFor(t, mod, mentions("example.com/other is imported"))
		contains(t, "diagnostics", strings.Join(lines(p.Diagnostics), "\n"), "0:0-0:")

		where := span{Start: position{Line: at.line}, End: position{Line: at.line}}
		a := pick(t, c.actionsAt(t, at.path, where, quickFix), "Add example.com/other to go.mod")

		edit, r := c.run(t, a)
		if r.Error != nil || edit == nil {
			t.Fatalf("edit %+v, error %v", edit, r.Error)
		}

		got, _ := edit.after(t, mod, text)
		contains(t, "go.mod", got, "example.com/other v1.0.0")

		if strings.Contains(got, "indirect") {
			t.Errorf("an imported module is marked indirect:\n%s", got)
		}

		got, _ = edit.after(t, sum, "")
		contains(t, "go.sum", got, "example.com/other v1.0.0 h1:")
	}

	c := moduleEditor(t, root)
	// The line of an import that is provided has nothing to add.
	if got := c.actionsAt(t, file, span{Start: position{Line: 3}, End: position{Line: 3}}, quickFix); len(got) != 0 {
		t.Errorf("actions = %+v", got)
	}

	if read(t, mod) != text || read(t, sum) != "" {
		t.Error("a module file was written")
	}
}

func TestServe_CommandsRefuseWhatIsNoModuleRequirement(t *testing.T) {
	moduleProxy(t)

	root := writeTree(t, map[string]string{"go.mod": requiresDep, "a.go": "package a\n"})
	c := moduleEditor(t, root)

	for _, arguments := range []map[string]any{
		{"uri": uriOf(filepath.Join(root, "a.go")), "package": "example.com/dep"},
		{"uri": uriOf(filepath.Join(root, "go.mod")), "package": "-modfile=x"},
	} {
		_, r := c.run(t, offeredAction{Command: &command{Command: addRequirementCommand, Arguments: []any{arguments}}})
		if r.Error == nil {
			t.Errorf("%v was run", arguments)
		}
	}
}

func TestServe_GoWorkIsCheckedAndFormatted(t *testing.T) {
	asked := moduleProxy(t)

	work := "go 1.22\n\nuse (\n\t./one\n\t./two\n)\n"
	root := writeTree(t, map[string]string{
		"go.work": work,
		// A sibling that only the go.work provides is no missing module.
		"one/go.mod": "module example.com/one\n\ngo 1.22\n\nrequire example.com/two v0.0.0\n",
		"one/a.go":   "package one\n\nimport \"example.com/two\"\n\nvar _ = two.T\n",
		"two/go.mod": "module example.com/two\n\ngo 1.22\n",
		"two/b.go":   "package two\n\nconst T = 1\n",
	})
	path, one := filepath.Join(root, "go.work"), filepath.Join(root, "one", "go.mod")

	c := moduleEditor(t, root)
	c.openText(t, one, "go.mod", read(t, one))
	c.publishedFor(t, one, clean)
	c.openText(t, path, "go.work", work)
	c.publishedFor(t, path, clean)

	c.change(t, path, "go 1.22\n\nuse (\n\t./one\n\t./two\n\t./three\n)\n")
	p := c.publishedFor(t, path, func(p published) bool { return !clean(p) })
	contains(t, "diagnostics", strings.Join(lines(p.Diagnostics), "\n"), "5:", "three")

	write(t, filepath.Join(root, "two", "go.mod"), "module example.com/two\n\ngo 1.23\n")
	c.change(t, path, work)
	p = c.publishedFor(t, path, mentions("requires go >= 1.23"))
	contains(t, "diagnostics", strings.Join(lines(p.Diagnostics), "\n"), "4:1-4:6")
	write(t, filepath.Join(root, "two", "go.mod"), "module example.com/two\n\ngo 1.22\n")

	// The emoji takes two UTF-16 units.
	c.change(t, path, "go 1.22\n\nuse ./😀\n")
	p = c.publishedFor(t, path, mentions("😀"))
	contains(t, "diagnostics", strings.Join(lines(p.Diagnostics), "\n"), "2:0-2:8")

	c.change(t, path, "go 1.22\n\nuse (\n")
	p = c.publishedFor(t, path, func(p published) bool { return !clean(p) })
	contains(t, "diagnostics", strings.Join(lines(p.Diagnostics), "\n"), "1 syntax")

	messy := "go    1.22\nuse ./one\n"
	c.change(t, path, messy)

	if got := edited(t, utf16Encoding, messy, formattingOf(t, c, path)); got != "go 1.22\n\nuse ./one\n" {
		t.Errorf("formatted = %q", got)
	}

	if asked.Load() != 0 || read(t, path) != work {
		t.Error("the proxy was asked or go.work written")
	}

	_, err := os.Stat(path + ".sum")
	if err == nil {
		t.Error("go.work.sum was written")
	}
}

func TestServe_AdvertisesTidyBesideTheOtherActions(t *testing.T) {
	r := connect(t).ask(t, "initialize", map[string]any{"capabilities": map[string]any{
		"workspace":    map[string]any{"applyEdit": true},
		"textDocument": map[string]any{"codeAction": map[string]any{"resolveSupport": map[string]any{"properties": []string{"edit"}}}},
	}})

	for _, want := range []string{`"quickfix"`, `"refactor.extract"`, `"source.tidy"`, `"resolveProvider":true`, `"executeCommandProvider"`} {
		if !strings.Contains(string(r.Result), want) {
			t.Errorf("%s lacks %s", r.Result, want)
		}
	}
}

// Some editors show the first line of a failure only.
func TestServe_AFailedTidyStartsWithItsReason(t *testing.T) {
	moduleProxy(t)

	text := "module example.com/a\n\ngo 1.22\n"
	root := writeTree(t, map[string]string{"go.mod": text, "a.go": "package a\n\nimport _ \"example.com/nowhere\"\n"})
	c := moduleEditor(t, root)

	_, r := c.run(t, pick(t, c.actionsAt(t, filepath.Join(root, "go.mod"), span{}), "Run go mod tidy"))
	if r.Error == nil {
		t.Fatal("tidy did not fail")
	}

	first, _, _ := strings.Cut(r.Error.Message, "\n")
	if strings.Contains(first, "finding module") || strings.Contains(first, "downloading") || !strings.Contains(first, "example.com/nowhere") {
		t.Errorf("message starts %q", first)
	}
}

func TestServe_AGoVersionTooNewIsSaidInTheTermsOfTheModule(t *testing.T) {
	moduleProxy(t)

	text := "module example.com/a\n\ngo 1.22\n\nrequire example.com/dep v1.0.0\n"
	root := writeTree(t, map[string]string{"go.mod": text, "a.go": usesDep})
	mod := filepath.Join(root, "go.mod")

	c := moduleEditor(t, root)
	c.openText(t, mod, "go.mod", text)
	newer := strings.Replace(text, "go 1.22", "go 1.99", 1)
	c.change(t, mod, newer)

	p := c.publishedFor(t, mod, mentions("1.99"))

	if got := strings.Join(lines(p.Diagnostics), "\n"); strings.Contains(got, "gorefactor-mod") {
		t.Errorf("diagnostics name the copy: %s", got)
	}

	// Saved, so that the folder itself asks for the newer toolchain.
	write(t, mod, newer)

	r := c.ask(t, "textDocument/hover", at(mod, 4, 14))
	if r.Error != nil {
		t.Errorf("hover: %s", r.Error.Message)
	}
}

// go build takes a vendor folder, so what is not in the module cache is no error.
func TestServe_AVendoredRequirementIsFoundInTheVendorFolder(t *testing.T) {
	moduleProxy(t)

	text := "module example.com/a\n\ngo 1.22\n\nrequire example.com/dep v1.0.0\n"
	root := writeTree(t, map[string]string{
		"go.mod": text, "a.go": usesDep,
		"vendor/modules.txt":          "# example.com/dep v1.0.0\n## explicit; go 1.22\nexample.com/dep\n",
		"vendor/example.com/dep/x.go": "package dep\n\nfunc D[T any](v T) T { return v }\n",
	})
	mod := filepath.Join(root, "go.mod")

	c := moduleEditor(t, root)
	c.openText(t, mod, "go.mod", text)

	p := c.publishedFor(t, mod, func(published) bool { return true })
	if len(p.Diagnostics) != 0 {
		t.Errorf("diagnostics: %v", lines(p.Diagnostics))
	}

	got := replied[hover](t, c.ask(t, "textDocument/hover", at(mod, 4, 14)))
	if strings.Contains(got.Contents.Value, "No package of the module needs it") {
		t.Errorf("hover: %s", got.Contents.Value)
	}
}

// The go command of an editor that leaves is stopped, and its copy removed.
func TestServe_LeavingStopsGoCommandsAndRemovesTheirCopies(t *testing.T) {
	moduleProxy(t)

	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}

	bin, temp := t.TempDir(), t.TempDir()
	started := filepath.Join(bin, "started")
	// Stands in for a go list that takes long on the copy of go.mod.
	script := "#!/bin/sh\ncase \"$*\" in *-modfile=*) touch " + started + "; exec sleep 60;; esac\nexec " + goTool + " \"$@\"\n"

	err = os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	text := "module example.com/a\n\ngo 1.22\n"
	root := writeTree(t, map[string]string{"go.mod": text, "a.go": "package a\n"})

	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMPDIR", temp)

	inR, inW := io.Pipe()
	served := make(chan error, 1)

	go func() { served <- Serve(inR, io.Discard, slog.New(slog.DiscardHandler)) }()

	c := &client{in: inW}
	c.send(t, map[string]any{"id": 1, "method": "initialize", "params": map[string]any{"rootUri": uriOf(root), "capabilities": map[string]any{
		"textDocument": map[string]any{"publishDiagnostics": map[string]any{}},
	}}})
	c.send(t, map[string]any{"method": "initialized", "params": map[string]any{}})
	c.openText(t, filepath.Join(root, "go.mod"), "go.mod", text)

	for deadline := time.Now().Add(patience); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("go did not start")
		}
	}

	c.send(t, map[string]any{"id": 2, "method": "shutdown"})
	c.send(t, map[string]any{"method": "exit"})

	err = <-served
	if err != nil {
		t.Fatal(err)
	}

	left, err := filepath.Glob(filepath.Join(temp, "gorefactor-mod-*"))
	if err != nil || len(left) > 0 {
		t.Errorf("left behind: %v %v", left, err)
	}
}

func TestServe_AModuleCommandFailsWhenTheClientDoesNotApplyItsEdit(t *testing.T) {
	moduleProxy(t)

	root := writeTree(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.22\n", "go.sum": "", "a.go": usesDep})
	c := moduleEditor(t, root)
	a := pick(t, c.actionsAt(t, filepath.Join(root, "go.mod"), span{}), "Run go mod tidy")

	c.lastID++
	c.send(t, map[string]any{"id": c.lastID, "method": "workspace/executeCommand", "params": a.Command})

	for {
		r := c.receive(t)

		switch r.Method {
		case "workspace/applyEdit":
			c.send(t, map[string]any{"id": r.ID, "result": map[string]any{"applied": false, "failureReason": "no room"}})
		case "":
			if r.Error == nil || !strings.Contains(r.Error.Message, "no room") {
				t.Errorf("reply = %s %+v", r.Result, r.Error)
			}

			return
		}
	}
}
