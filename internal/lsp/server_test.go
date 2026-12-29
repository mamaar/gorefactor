package lsp

import (
	"bufio"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// client talks to a server over pipes, one reply at a time.
type client struct {
	in     *io.PipeWriter
	out    *bufio.Reader
	outW   *io.PipeWriter
	served chan error
	lastID int
}

func connect(tb testing.TB) *client {
	tb.Helper()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &client{in: inW, out: bufio.NewReader(outR), outW: outW, served: make(chan error, 1)}

	ended := make(chan struct{})

	go func() {
		defer close(ended)

		wait, err := answerClient(inR, outW, slog.New(slog.NewTextHandler(io.Discard, nil)))
		c.served <- err

		wait()
	}()

	// A server left running keeps watching, and there is a limit to watchers.
	tb.Cleanup(func() {
		_ = inW.Close()
		_ = outR.Close()

		<-ended
	})

	return c
}

func (c *client) send(tb testing.TB, m map[string]any) {
	tb.Helper()

	err := writeMessage(c.in, m)
	if err != nil {
		tb.Fatal(err)
	}
}

// reply is any message of the server: Method is set for what it asks or tells.
type reply struct {
	ID     int             `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

func (c *client) receive(tb testing.TB) reply {
	tb.Helper()

	r, err := c.read()
	if err != nil {
		tb.Fatal(err)
	}

	return r
}

// read is receive for a goroutine other than the test's.
func (c *client) read() (reply, error) {
	var r reply

	header, err := c.out.ReadString('\n')
	if err != nil {
		return r, err
	}

	var length int

	err = json.Unmarshal([]byte(header[len("Content-Length: "):len(header)-2]), &length)
	if err != nil {
		return r, err
	}

	body := make([]byte, length+2)

	_, err = io.ReadFull(c.out, body)
	if err != nil {
		return r, err
	}

	return r, json.Unmarshal(body, &r)
}

func (c *client) ask(tb testing.TB, method string, params any) reply {
	tb.Helper()

	c.lastID++
	c.send(tb, map[string]any{"id": c.lastID, "method": method, "params": params})

	r := c.receive(tb)
	for r.Method == "textDocument/publishDiagnostics" { // comes when it will
		r = c.receive(tb)
	}

	if r.ID != c.lastID {
		tb.Fatalf("reply to %d, want %d", r.ID, c.lastID)
	}

	return r
}

func (c *client) start(t *testing.T, root string, encodings ...string) {
	t.Helper()

	r := c.ask(t, "initialize", map[string]any{
		"rootUri":      uriOf(root),
		"capabilities": map[string]any{"general": map[string]any{"positionEncodings": encodings}},
	})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	c.send(t, map[string]any{"method": "initialized", "params": map[string]any{}})
}

func at(path string, line, character int) map[string]any {
	return map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
		"position":     position{Line: line, Character: character},
		"context":      map[string]any{"includeDeclaration": true},
	}
}

func decoded(t *testing.T, r reply) []location {
	t.Helper()

	if r.Error != nil {
		t.Fatal(r.Error)
	}

	var out []location

	err := json.Unmarshal(r.Result, &out)
	if err != nil {
		t.Fatal(err)
	}

	return out
}

func writeModule(t *testing.T, source string) (root, path string) {
	t.Helper()

	root = filepath.Join(t.TempDir(), "with space")
	path = filepath.Join(root, "a.go")

	err := os.MkdirAll(root, 0o755)
	if err != nil {
		t.Fatal(err)
	}

	for name, content := range map[string]string{"go.mod": "module example.com/a\n\ngo 1.22\n", "a.go": source} {
		err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}

	return root, path
}

func TestServe_PositionsFollowTheNegotiatedEncoding(t *testing.T) {
	// "𝄞é" before the use takes 6 bytes and 3 UTF-16 units.
	root, path := writeModule(t, "package a\n\nconst C = 1\n\nvar _, _ = \"𝄞é\", C\n")

	for _, tc := range []struct {
		encodings []string
		character int
	}{
		{[]string{"utf-16", "utf-8"}, 21},
		{[]string{"utf-16"}, 18},
		{nil, 18},
	} {
		c := connect(t)
		c.start(t, root, tc.encodings...)

		use := location{URI: uriOf(path), Range: span{position{4, tc.character}, position{4, tc.character + 1}}}
		declared := location{URI: uriOf(path), Range: span{position{2, 6}, position{2, 7}}}

		got := decoded(t, c.ask(t, "textDocument/definition", at(path, 4, tc.character)))
		if !reflect.DeepEqual(got, []location{declared}) {
			t.Errorf("%v: definition = %+v, want %+v", tc.encodings, got, declared)
		}

		got = decoded(t, c.ask(t, "textDocument/references", at(path, 2, 6)))
		if !reflect.DeepEqual(got, []location{declared, use}) {
			t.Errorf("%v: references = %+v, want %+v and %+v", tc.encodings, got, declared, use)
		}
	}
}

func TestServe_FollowsFilesChangedOnDisk(t *testing.T) {
	root, path := writeModule(t, "package a\n\nfunc F() {}\n")
	c := connect(t)
	c.start(t, root)

	before := decoded(t, c.ask(t, "textDocument/definition", at(path, 2, 5)))
	if len(before) != 1 {
		t.Fatalf("definition = %+v before the edit", before)
	}

	err := os.WriteFile(path, []byte("package a\n\n\n\nfunc F() {}\n\nvar _ = F\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	c.send(t, map[string]any{"method": "workspace/didChangeWatchedFiles", "params": map[string]any{
		"changes": []map[string]any{{"uri": "git:/a.go", "type": 2}, {"uri": uriOf(path), "type": 2}},
	}})

	got := decoded(t, c.ask(t, "textDocument/definition", at(path, 6, 8)))
	if len(got) != 1 || got[0].Range.Start != (position{4, 5}) {
		t.Errorf("definition = %+v, want line 5", got)
	}
}

func TestServe_AnswersForTheTextOfOpenDocuments(t *testing.T) {
	root, path := writeModule(t, "package a\n\nfunc F() {}\n")
	c := connect(t)
	c.start(t, root)

	define := func(line int) []location {
		t.Helper()
		return decoded(t, c.ask(t, "textDocument/definition", at(path, line, 8)))
	}

	c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path), "languageId": "go", "version": 1, "text": "package a\n\nfunc F() {}\n\nvar _ = F\n"},
	}})

	got := define(4)
	if len(got) != 1 || got[0].Range.Start != (position{2, 5}) {
		t.Errorf("definition in the opened text = %+v, want line 3", got)
	}

	c.send(t, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
		"textDocument":   map[string]any{"uri": uriOf(path), "version": 2},
		"contentChanges": []map[string]any{{"text": "package a\n\n\nfunc F() {}\n\nvar _ = F\n"}},
	}})

	got = define(5)
	if len(got) != 1 || got[0].Range.Start != (position{3, 5}) {
		t.Errorf("definition in the changed text = %+v, want line 4", got)
	}

	c.send(t, map[string]any{"method": "textDocument/didClose", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
	}})

	r := c.ask(t, "textDocument/definition", at(path, 5, 8))
	if r.Error == nil {
		t.Errorf("line 6 is still there after closing: %s", r.Result)
	}
}

func TestServe_AnswersWhatItCannotDo(t *testing.T) {
	root, path := writeModule(t, "package a\n\n// nothing\nvar _ = len(\"\")\n")
	c := connect(t)

	r := c.ask(t, "textDocument/definition", at(path, 0, 0))
	if r.Error == nil || r.Error.Code != codeNotInitialized {
		t.Errorf("before initialize: %+v", r.Error)
	}

	c.start(t, root)

	got := decoded(t, c.ask(t, "textDocument/definition", at(path, 2, 4)))
	if len(got) != 0 {
		t.Errorf("definition in a comment = %+v", got)
	}

	for method, code := range map[string]int{"textDocument/codeLens": codeMethodNotFound, "textDocument/references": codeInternal} {
		r := c.ask(t, method, at(path, 3, 8))
		if r.Error == nil || r.Error.Code != code {
			t.Errorf("%s: error = %+v, want code %d", method, r.Error, code)
		}
	}

	r = c.ask(t, "shutdown", nil)
	if r.Error != nil || string(r.Result) != "null" {
		t.Errorf("shutdown = %s, %+v", r.Result, r.Error)
	}

	c.send(t, map[string]any{"method": "exit"})

	err := <-c.served
	if err != nil {
		t.Errorf("Serve = %v after exit", err)
	}
}

func TestServe_ExitWithoutShutdownIsAnError(t *testing.T) {
	c := connect(t)
	c.send(t, map[string]any{"method": "exit"})

	err := <-c.served
	if err == nil {
		t.Error("no error")
	}
}

func TestServe_EndsWhenTheClientGoes(t *testing.T) {
	c := connect(t)

	err := c.in.Close()
	if err != nil {
		t.Fatal(err)
	}

	err = <-c.served
	if err != nil {
		t.Errorf("Serve = %v", err)
	}
}

func TestServe_ReferencesToAnErrorMethodIncludeCallsThroughErrorInItsPackage(t *testing.T) {
	root, path := writeModule(t, "package a\n\ntype E struct{}\n\nfunc (E) Error() string { return \"\" }\n")
	test := filepath.Join(root, "a_test.go")

	err := os.WriteFile(test, []byte("package a\n\nfunc f(err error) string { return err.Error() }\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	c := connect(t)
	c.start(t, root)

	got := decoded(t, c.ask(t, "textDocument/references", at(path, 4, 9)))
	want := []location{
		{URI: uriOf(path), Range: span{position{4, 9}, position{4, 14}}},
		{URI: uriOf(test), Range: span{position{2, 38}, position{2, 43}}},
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("references = %+v, want %+v", got, want)
	}
}

func TestServe_ADiscardingBlankNamesNothing(t *testing.T) {
	root, path := writeModule(t, "package a\n\nfunc f(b int) {\n\t_, b = 1, 2\n\t_ = b\n}\n")
	c := connect(t)
	c.start(t, root)

	for _, blank := range []position{{3, 1}, {4, 1}} {
		for _, method := range []string{"textDocument/definition", "textDocument/references"} {
			got := decoded(t, c.ask(t, method, at(path, blank.Line, blank.Character)))
			if len(got) != 0 {
				t.Errorf("%s at %+v = %+v", method, blank, got)
			}
		}
	}
}
