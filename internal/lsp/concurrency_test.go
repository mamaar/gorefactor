package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mamaar/gorefactor/pkg/navigation"
)

// serve adds a request the server answers with m for the length of the test.
func serve(t *testing.T, name string, m method) {
	t.Helper()

	methods[name] = m

	t.Cleanup(func() { delete(methods, name) })
}

// blocking is a request that runs until released, whether or not it is cancelled.
type blocking struct{ started, release, returned chan struct{} }

func block(t *testing.T) blocking {
	t.Helper()

	b := blocking{make(chan struct{}, 1), make(chan struct{}), make(chan struct{}, 1)}

	serve(t, "test/block", func(*server, context.Context, *navigation.Snapshot, json.RawMessage) (any, error) {
		b.started <- struct{}{}

		<-b.release

		b.returned <- struct{}{}

		return "ran", nil
	})

	return b
}

// request sends a request without waiting for the reply, and returns its id.
func (c *client) request(t *testing.T, method string, params any) int {
	t.Helper()

	c.lastID++
	c.send(t, map[string]any{"id": c.lastID, "method": method, "params": params})

	return c.lastID
}

func (c *client) cancel(t *testing.T, id int) {
	t.Helper()
	c.send(t, map[string]any{"method": "$/cancelRequest", "params": map[string]any{"id": id}})
}

// end closes the connection and returns what the server still had to say.
func (c *client) end(t *testing.T) []byte {
	t.Helper()

	rest := make(chan []byte)

	go func() {
		b, _ := io.ReadAll(c.out)
		rest <- b
	}()

	err := c.in.Close()
	if err != nil {
		t.Fatal(err)
	}

	err = <-c.served
	if err != nil {
		t.Fatal(err)
	}

	// The server does not close its end.
	err = c.outW.Close()
	if err != nil {
		t.Fatal(err)
	}

	return <-rest
}

func wantCancelled(t *testing.T, r reply, id int) {
	t.Helper()

	if r.ID != id || r.Error == nil || r.Error.Code != codeCancelled {
		t.Fatalf("reply = %d %s %+v, want %d cancelled", r.ID, r.Result, r.Error, id)
	}
}

func TestServe_ACancelledRunningRequestIsAnsweredOnceAndHoldsUpNoOther(t *testing.T) {
	b := block(t)
	root, path := writeModule(t, "package a\n\nvar V int\n")
	c := connect(t)
	c.start(t, root)

	id := c.request(t, "test/block", nil)

	<-b.started

	got := decoded(t, c.ask(t, "textDocument/definition", at(path, 2, 4)))
	if len(got) != 1 {
		t.Errorf("definition while another request runs = %+v", got)
	}

	c.cancel(t, id)
	wantCancelled(t, c.receive(t), id)

	close(b.release)
	<-b.returned

	rest := c.end(t)
	if len(rest) > 0 {
		t.Errorf("answered again: %s", rest)
	}
}

func TestServe_DoesNotStartACancelledRequest(t *testing.T) {
	b := block(t)
	ran := false

	serve(t, "test/run", func(*server, context.Context, *navigation.Snapshot, json.RawMessage) (any, error) {
		ran = true
		return "ran", nil
	})

	root, path := writeModule(t, "package a\n\nvar V int\n")
	c := connect(t)
	c.start(t, root)

	c.request(t, "test/block", nil)
	<-b.started

	// The edit waits for the running request, and test/run for the edit.
	c.change(t, path, "package a\n\nvar W int\n")
	id := c.request(t, "test/run", nil)
	c.cancel(t, id)
	wantCancelled(t, c.receive(t), id)

	close(b.release)

	r := c.receive(t)
	if string(r.Result) != `"ran"` {
		t.Errorf("the blocked request: %s %+v", r.Result, r.Error)
	}

	c.ask(t, "textDocument/definition", at(path, 2, 4))

	if ran {
		t.Error("a cancelled request was started")
	}
}

func TestConn_KeepsNothingOfRequestsThatAreOver(t *testing.T) {
	c := newConn(io.Discard, slog.New(slog.DiscardHandler))
	r := c.admit(json.RawMessage("1"))
	c.finish(r, nil, nil)

	for _, id := range []string{"1", "2"} {
		c.cancel(json.RawMessage(`{"id":` + id + `}`))
	}

	if len(c.pending) != 0 {
		t.Errorf("kept %d requests", len(c.pending))
	}
}

func TestServe_APanicFailsItsRequestOnly(t *testing.T) {
	serve(t, "test/panic", func(*server, context.Context, *navigation.Snapshot, json.RawMessage) (any, error) {
		panic("boom")
	})

	root, path := writeModule(t, "package a\n\nvar V int\n")
	c := connect(t)
	c.start(t, root)

	r := c.ask(t, "test/panic", nil)
	if r.Error == nil || r.Error.Code != codeInternal || !strings.Contains(r.Error.Message, "boom") {
		t.Errorf("error = %+v", r.Error)
	}

	// The edit would wait for ever if the panic had kept the text held.
	c.change(t, path, "package a\n\nvar  V int\n")

	got := decoded(t, c.ask(t, "textDocument/definition", at(path, 2, 5)))
	if len(got) != 1 {
		t.Errorf("definition after a panic = %+v", got)
	}
}

func (c *client) change(tb testing.TB, path, text string) {
	tb.Helper()
	c.send(tb, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
		"textDocument":   map[string]any{"uri": uriOf(path), "version": 2},
		"contentChanges": []map[string]any{{"text": text}},
	}})
}

func (c *client) didOpen(tb testing.TB, path, text string) {
	tb.Helper()
	c.send(tb, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path), "languageId": "go", "version": 1, "text": text},
	}})
}

// receiveAll returns the next n replies by id.
func (c *client) receiveAll(t *testing.T, n int) map[int]reply {
	t.Helper()

	out := make(map[int]reply)

	for range n {
		r := c.receive(t)

		_, twice := out[r.ID]
		if twice {
			t.Fatalf("two replies to %d", r.ID)
		}

		out[r.ID] = r
	}

	return out
}

func TestServe_EachRequestSeesTheEditsSentBeforeItAndNoLater(t *testing.T) {
	root, path := writeModule(t, "package a\n\nfunc F() {}\n\nvar _ = F\n")
	c := connect(t)
	c.start(t, root)

	want := make(map[int]position)

	for i := range 30 {
		blank := strings.Repeat("\n", i%5)
		c.change(t, path, "package a\n\n"+blank+"func F() {}\n\nvar _ = F\n")

		for range 3 {
			want[c.request(t, "textDocument/definition", at(path, 4+i%5, 8))] = position{2 + i%5, 5}
		}
	}

	for id, r := range c.receiveAll(t, len(want)) {
		got := decoded(t, r)
		if len(got) != 1 || got[0].Range.Start != want[id] {
			t.Errorf("request %d = %+v, want %+v", id, got, want[id])
		}
	}
}

func writeFiles(t *testing.T, files map[string]string) (root string) {
	t.Helper()

	root = t.TempDir()

	for name, content := range files {
		path := filepath.Join(root, name)

		err := os.MkdirAll(filepath.Dir(path), 0o755)
		if err != nil {
			t.Fatal(err)
		}

		err = os.WriteFile(path, []byte(content), 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}

	return root
}

// TestServe_ConcurrentLookupsAndEdits is what the race detector runs over:
// lookups that load, check and index, with edits and disk changes between them.
func TestServe_ConcurrentLookupsAndEdits(t *testing.T) {
	files := map[string]string{
		"go.mod":        "module example.com/a\n\ngo 1.22\n",
		"a.go":          "package a\n\nimport (\n\t\"sort\"\n\t\"strings\"\n\t\"unsafe\"\n)\n\ntype I interface{ M() }\n\ntype G[T any] struct{}\n\nfunc (G[T]) M() {}\n\nvar _ = strings.Cut\nvar _ unsafe.Pointer\nvar _ = len(\"𝄞\")\nvar _ = sort.Ints\n",
		"x_test.go":     "package a_test\n\nimport \"example.com/a\"\n\nvar _ = a.G[int].M\n",
		"b/b.go":        "package b\n\nimport \"example.com/a\"\n\nfunc F(i a.I) { i.M() }\n",
		"b/broken.go":   "package b\n\nfunc {\n",
		"b/b_test.go":   "package b\n\nvar _ = F\n",
		"w_windows.go":  "package a\n\nvar W int\n\nvar _ = W\n",
		"nested/go.mod": "module example.com/nested\n\ngo 1.22\n",
		"nested/n.go":   "package nested\n\nimport \"errors\"\n\nvar _ = errors.New\n",
	}
	root := writeFiles(t, files)
	c := connect(t)
	c.start(t, root)

	places := []struct {
		file            string
		line, character int
	}{
		{"a.go", 12, 12}, // M
		{"a.go", 14, 16}, // strings.Cut
		{"a.go", 15, 13}, // unsafe.Pointer
		{"a.go", 16, 9},  // len
		{"a.go", 17, 13}, // sort.Ints
		{"x_test.go", 4, 17},
		{"b/b.go", 4, 18},
		{"b/b_test.go", 2, 8},
		{"w_windows.go", 4, 8},
		{"nested/n.go", 4, 15},
	}
	dependencies := []string{"strings/strings.go", "sort/sort.go"}

	// The files of the dependencies are asked from too.
	for _, name := range dependencies {
		found := decoded(t, c.ask(t, "textDocument/definition", at(filepath.Join(root, "a.go"), 14, 16)))
		if len(found) != 1 {
			t.Fatalf("definition of strings.Cut = %+v", found)
		}

		path, err := pathOf(found[0].URI)
		if err != nil {
			t.Fatal(err)
		}

		places = append(places, struct {
			file            string
			line, character int
		}{filepath.Join(filepath.Dir(filepath.Dir(path)), name), 0, 0})
	}

	for i := len(places) - len(dependencies); i < len(places); i++ {
		content, err := os.ReadFile(places[i].file)
		if err != nil {
			t.Fatal(err)
		}

		offset := strings.Index(string(content), "\nfunc ") + len("\nfunc ")
		p := utf16Encoding.position(content, offset)
		places[i].line, places[i].character = p.Line, p.Character
	}

	ids := 0

	for round := range 6 {
		for range 3 {
			for _, p := range places {
				path := p.file
				if !filepath.IsAbs(path) {
					path = filepath.Join(root, path)
				}

				for _, method := range []string{"textDocument/definition", "textDocument/references"} {
					c.request(t, method, at(path, p.line, p.character))

					ids++
				}
			}
		}

		// Comments at the end move nothing that is asked about.
		comment := fmt.Sprintf("\n// %d\n", round)
		c.change(t, filepath.Join(root, "a.go"), files["a.go"]+comment)

		// Renamed into place: a lookup must not read half of it.
		saved := filepath.Join(root, "b/saved")

		err := os.WriteFile(saved, []byte(files["b/b_test.go"]+comment), 0o644)
		if err != nil {
			t.Fatal(err)
		}

		err = os.Rename(saved, filepath.Join(root, "b/b_test.go"))
		if err != nil {
			t.Fatal(err)
		}

		c.send(t, map[string]any{"method": "workspace/didChangeWatchedFiles", "params": map[string]any{
			"changes": []map[string]any{{"uri": uriOf(filepath.Join(root, "b/b_test.go")), "type": 2}},
		}})
	}

	for id, r := range c.receiveAll(t, ids) {
		// The builtin and unsafe have no references to list.
		if r.Error != nil && !strings.Contains(r.Error.Message, "builtin") {
			t.Errorf("request %d: %+v", id, r.Error)
		}
	}

	c.end(t)
}

func (c *client) initialize(tb testing.TB, params map[string]any) reply {
	tb.Helper()

	r := c.ask(tb, "initialize", params)
	if r.Error != nil {
		tb.Fatal(r.Error)
	}

	c.send(tb, map[string]any{"method": "initialized", "params": map[string]any{}})

	return r
}

// asked returns the next message, which is to be the server's method.
func (c *client) asked(t *testing.T, method string) reply {
	t.Helper()

	r := c.receive(t)
	if r.Method != method {
		t.Fatalf("got %+v, want %s", r, method)
	}

	return r
}

func TestServe_AsksTheClientToWatchWhenItCan(t *testing.T) {
	root, path := writeModule(t, "package a\n\nvar V int\n")
	c := connect(t)
	c.initialize(t, map[string]any{
		"rootUri":      uriOf(root),
		"capabilities": map[string]any{"workspace": map[string]any{"didChangeWatchedFiles": map[string]any{"dynamicRegistration": true}}},
	})

	r := c.asked(t, "client/registerCapability")
	for _, want := range []string{`"workspace/didChangeWatchedFiles"`, `"**/*.go"`, `"**/go.mod"`, `"**/go.sum"`, `"**/go.work"`} {
		if !strings.Contains(string(r.Params), want) {
			t.Errorf("registration %s lacks %s", r.Params, want)
		}
	}

	c.send(t, map[string]any{"id": r.ID, "result": nil})

	got := decoded(t, c.ask(t, "textDocument/definition", at(path, 2, 4)))
	if len(got) != 1 {
		t.Errorf("definition = %+v", got)
	}
}

// eventually asks until the server has noticed a change on disk.
func (c *client) eventually(t *testing.T, path string, line, character int, want position) {
	t.Helper()

	var r reply

	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		r = c.ask(t, "textDocument/definition", at(path, line, character))

		var got []location
		if r.Error == nil && json.Unmarshal(r.Result, &got) == nil && len(got) == 1 && got[0].Range.Start == want {
			return
		}
	}

	t.Errorf("definition = %s %+v, want %+v", r.Result, r.Error, want)
}

func TestServe_WatchesWhenTheClientCannot(t *testing.T) {
	root, path := writeModule(t, "package a\n\nfunc F() {}\n")
	c := connect(t)
	c.start(t, root)
	c.eventually(t, path, 2, 5, position{2, 5})

	err := os.WriteFile(path, []byte("package a\n\n\nfunc F() {}\n\nvar _ = F\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	c.eventually(t, path, 5, 8, position{3, 5})
}

func TestServe_ServesEveryWorkspaceFolder(t *testing.T) {
	a, pathA := writeModule(t, "package a\n\nfunc F() {}\n\nvar _ = F\n")
	b, pathB := writeModule(t, "package a\n\n\nfunc G() {}\n\nvar _ = G\n")
	folder := func(path string) map[string]any { return map[string]any{"uri": uriOf(path), "name": path} }

	c := connect(t)
	r := c.initialize(t, map[string]any{"workspaceFolders": []any{folder(a), folder(b)}, "capabilities": map[string]any{}})

	if !strings.Contains(string(r.Result), `"changeNotifications":true`) {
		t.Errorf("folder changes are not asked for: %s", r.Result)
	}

	define := func(path string, line int) reply {
		t.Helper()
		return c.ask(t, "textDocument/definition", at(path, line, 8))
	}

	change := func(added, removed []any) {
		t.Helper()
		c.send(t, map[string]any{"method": "workspace/didChangeWorkspaceFolders", "params": map[string]any{
			"event": map[string]any{"added": added, "removed": removed},
		}})
	}

	if len(decoded(t, define(pathA, 4))) != 1 || len(decoded(t, define(pathB, 5))) != 1 {
		t.Fatal("a folder is not served")
	}

	change(nil, []any{folder(a)})

	if define(pathA, 4).Error == nil {
		t.Error("a removed folder is still served")
	}

	change([]any{folder(a)}, nil)

	if len(decoded(t, define(pathA, 4))) != 1 {
		t.Error("an added folder is not served")
	}
}

func TestServe_WithoutAFolderServesTheModuleOfTheFirstFileOpened(t *testing.T) {
	root := writeFiles(t, map[string]string{
		"go.mod": "module example.com/a\n\ngo 1.22\n",
		"a.go":   "package a\n\nfunc F() {}\n",
		"b/b.go": "package b\n\nimport \"example.com/a\"\n\nvar _ = a.F\n",
	})
	c := connect(t)
	c.initialize(t, map[string]any{"capabilities": map[string]any{}})

	path := filepath.Join(root, "b/b.go")
	c.didOpen(t, path, "package b\n\nimport \"example.com/a\"\n\nvar _ = a.F\n")

	got := decoded(t, c.ask(t, "textDocument/definition", at(path, 4, 10)))
	if len(got) != 1 || got[0].URI != uriOf(filepath.Join(root, "a.go")) {
		t.Errorf("definition = %+v", got)
	}
}

func TestServe_ReportsLoading(t *testing.T) {
	root, _ := writeModule(t, "package a\n")
	c := connect(t)
	c.initialize(t, map[string]any{
		"rootUri":      uriOf(root),
		"capabilities": map[string]any{"window": map[string]any{"workDoneProgress": true}},
	})

	create := c.asked(t, "window/workDoneProgress/create")
	c.send(t, map[string]any{"id": create.ID, "result": nil})

	var kinds []string

	for range 2 {
		var p struct {
			Token int `json:"token"`
			Value struct {
				Kind string `json:"kind"`
			} `json:"value"`
		}

		err := json.Unmarshal(c.asked(t, "$/progress").Params, &p)
		if err != nil {
			t.Fatal(err)
		}

		if string(create.Params) != fmt.Sprintf(`{"token":%d}`, p.Token) {
			t.Errorf("progress for %d, created %s", p.Token, create.Params)
		}

		kinds = append(kinds, p.Value.Kind)
	}

	if !slices.Equal(kinds, []string{"begin", "end"}) {
		t.Errorf("progress = %v", kinds)
	}
}
