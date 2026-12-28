package tests_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

const semanticsMain = `package main

import "example.com/threadmcp/store"

type App struct {
	DB   *store.DB
	Name string
}

func main() {
	db := &store.DB{}
	app := &App{DB: db, Name: "a"}
	go app.Run()
	app.Run()
}

func (a *App) Run() { a.DB.Put(a.Name) }
`

const semanticsStore = `package store

type DB struct{ last string }

var puts int

func (d *DB) Put(s string) { d.last = s; puts++ }
`

func semanticsSession(t *testing.T, extra map[string]string) (*mcptest.Session, string) {
	t.Helper()

	files := map[string]string{"main.go": semanticsMain, "store/store.go": semanticsStore}
	maps.Copy(files, extra)

	dir := writeInlineWorkspace(t, files)
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	t.Cleanup(sess.Close)

	return sess, dir
}

// compact renders the result of a tool on one line.
func compact(t *testing.T, sess *mcptest.Session, tool string, args map[string]any) string {
	t.Helper()

	out, err := json.Marshal(callJSON(t, sess, tool, args))
	if err != nil {
		t.Fatal(err)
	}

	return string(out)
}

func TestSemanticTools_AnswerFocusedQueries(t *testing.T) {
	sess, _ := semanticsSession(t, nil)

	const module = "example.com/threadmcp"

	for _, tc := range []struct {
		tool string
		args map[string]any
		want []string
	}{
		{"call_graph", map[string]any{"symbol": "main", "direction": "callees", "depth": 2},
			[]string{`"callee":"example.com/threadmcp/store.DB.Put"`, `"mode":"go"`, `"resolution":"exact"`}},
		{"call_graph", map[string]any{"symbol": "DB.Put", "package": "store", "direction": "callers"},
			[]string{`"caller":"example.com/threadmcp.App.Run"`}},
		{"function_summary", map[string]any{"symbol": "App.Run"},
			[]string{`"target":"receiver.DB.last"`, `"op":"write"`, `"callee":"example.com/threadmcp/store.DB.Put"`, `"target":"example.com/threadmcp/store.puts"`}},
		{"value_flow", map[string]any{"symbol": "App.Run", "value": "receiver.Name"},
			[]string{`"kind":"stored"`, `"value":"receiver.last"`}},
		{"value_flow", map[string]any{"symbol": "DB.Put", "value": "s", "direction": "backward", "depth": 1},
			[]string{`"value":"receiver.Name"`}},
		{"object_mutations", map[string]any{"type": "DB", "package": module + "/store"},
			[]string{`"field":"last"`, `"function":"example.com/threadmcp/store.DB.Put"`}},
		{"field_usage", map[string]any{"type": "App"},
			[]string{`"read":["DB","Name"]`, `"name":"Name"`}},
		{"shared_state", map[string]any{},
			[]string{`"name":"example.com/threadmcp/store.puts"`, `"function":"example.com/threadmcp.main"`}},
		{"call_structure", map[string]any{"scope": []string{module}},
			[]string{`"from":"example.com/threadmcp"`, `"to":"example.com/threadmcp/store"`, `"max_depth":2`}},
	} {
		got := compact(t, sess, tc.tool, tc.args)
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s %v: no %s in %s", tc.tool, tc.args, want, got)
			}
		}
	}
}

func TestSemanticTools_RefuseWhatTheyCannotAnswer(t *testing.T) {
	sess, _ := semanticsSession(t, nil)

	for _, tc := range []struct {
		tool, want string
		args       map[string]any
	}{
		{"call_graph", "direction", map[string]any{"symbol": "main", "direction": "up"}},
		{"call_graph", "function not found: Nope", map[string]any{"symbol": "Nope", "direction": "callers"}},
		{"call_structure", "nosuch", map[string]any{"scope": []string{"example.com/nosuch/..."}}},
		{"shared_state", "nosuch", map[string]any{"scope": []string{"example.com/nosuch"}}},
		{"function_summary", "no build configuration", map[string]any{"symbol": "main", "build_config": "plan9/none"}},
		{"value_flow", "no parameter", map[string]any{"symbol": "DB.Put", "value": "x"}},
		{"object_mutations", "no field", map[string]any{"type": "DB", "field": "x"}},
	} {
		res := callTool(t, sess, tc.tool, tc.args)
		if !res.IsError || !strings.Contains(errText(res), tc.want) {
			t.Errorf("%s %v: %s, want an error naming %q", tc.tool, tc.args, errText(res), tc.want)
		}
	}
}

func TestSemanticTools_UseTheConfigurationThatDeclaresTheFunction(t *testing.T) {
	sess, _ := semanticsSession(t, map[string]string{
		"store/w_windows.go": "package store\n\nfunc OnWindows(d *DB) { d.last = \"\" }\n",
		"store/s_test.go":    "package store\n\nfunc onlyInTests(d *DB) { d.last = \"\" }\n",
	})

	got := compact(t, sess, "function_summary", map[string]any{"symbol": "OnWindows"})
	if !strings.Contains(got, `"build_config":"GOOS=windows"`) || !strings.Contains(got, `"target":"parameter[0].last"`) {
		t.Errorf("got %s", got)
	}

	res := callTool(t, sess, "function_summary", map[string]any{"symbol": "onlyInTests"})
	if !res.IsError {
		t.Errorf("a test function is found without include_tests: %s", errText(res))
	}

	got = compact(t, sess, "function_summary", map[string]any{"symbol": "onlyInTests", "include_tests": true})
	if !strings.Contains(got, `"target":"parameter[0].last"`) {
		t.Errorf("got %s", got)
	}
}

func TestSemanticTools_SeeAnEditAndSayWhatIsNotAnalysed(t *testing.T) {
	sess, dir := semanticsSession(t, nil)

	before := compact(t, sess, "function_summary", map[string]any{"symbol": "DB.Put"})
	if !strings.Contains(before, "receiver.last") {
		t.Fatalf("got %s", before)
	}

	write := func(src string) {
		err := os.WriteFile(filepath.Join(dir, "store/store.go"), []byte(src), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	write(strings.Replace(semanticsStore, "d.last = s; puts++", "_ = d.last", 1))

	after := compact(t, sess, "function_summary", map[string]any{"symbol": "DB.Put"})
	if strings.Contains(after, `"op":"write"`) {
		t.Errorf("the edit is not seen: %s", after)
	}

	write(semanticsStore + "\nfunc broken() { undefined() }\n")

	broken := compact(t, sess, "call_structure", map[string]any{})
	if !strings.Contains(broken, `"unanalyzed_packages":[{"package":"example.com/threadmcp/store"`) {
		t.Errorf("the package that does not type-check is not named: %s", broken)
	}
}
