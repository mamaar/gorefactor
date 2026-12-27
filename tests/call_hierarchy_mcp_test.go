package tests_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

type calledNode struct {
	Name     string `json:"name"`
	Package  string `json:"package"`
	Line     int    `json:"line"`
	Repeated bool   `json:"repeated"`
	Sites    []struct {
		Line int `json:"line"`
	} `json:"sites"`
	Calls []calledNode `json:"calls"`
}

// callTree lists calls, a line each with the lines of its sites, the calls of each indented.
func callTree(indent string, calls []calledNode) []string {
	var out []string

	for _, c := range calls {
		line := indent + c.Package + " " + c.Name + " at"
		for _, s := range c.Sites {
			line += fmt.Sprintf(" %d", s.Line)
		}

		if c.Repeated {
			line += " (repeated)"
		}

		out = append(out, line)
		out = append(out, callTree(indent+"  ", c.Calls)...)
	}

	return out
}

func callHierarchy(t *testing.T, files map[string]string, args map[string]any) ([]string, string) {
	t.Helper()

	files["go.mod"] = "module example.com/ch\n\ngo 1.22\n"
	dir := writeInlineWorkspace(t, files)

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	res, err := sess.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: "call_hierarchy", Arguments: args})
	if err != nil {
		t.Fatalf("call_hierarchy: %v", err)
	}

	if res.IsError {
		return nil, errText(res)
	}

	var out struct {
		Calls []calledNode `json:"calls"`
	}

	err = json.Unmarshal([]byte(errText(res)), &out)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	return callTree("", out.Calls), ""
}

func chainFiles() map[string]string {
	return map[string]string{
		"p/p.go": `package p

import "strings"

type Store interface{ Save(string) }

type Mem[T any] struct{}

func (Mem[T]) Save(s string) { strings.ToUpper(s) }

func Run(s Store) {
	s.Save("a")
	func() { s.Save("b") }()
}

func Top() {
	Run(Mem[int]{})
	Top()
}
`,
		"p/p_test.go":    "package p_test\n\nimport \"example.com/ch/p\"\n\nfunc use() { p.Run(nil) }\n",
		"p/p_windows.go": "package p\n\nfunc onWindows() { Run(nil) }\n",
	}
}

func TestCallHierarchy_IncomingCallsFollowToTheGivenDepth(t *testing.T) {
	for _, tc := range []struct {
		args map[string]any
		want []string
	}{
		{
			map[string]any{"symbol": "Mem.Save", "direction": "incoming"},
			[]string{"example.com/ch/p Run at 12 13"},
		},
		{
			map[string]any{"symbol": "Mem.Save", "direction": "incoming", "depth": 3},
			[]string{
				"example.com/ch/p Run at 12 13",
				"  example.com/ch/p Top at 17",
				"    example.com/ch/p Top at 18 (repeated)",
				"  example.com/ch/p use at 5",
				"  example.com/ch/p onWindows at 3",
			},
		},
	} {
		got, errMsg := callHierarchy(t, chainFiles(), tc.args)
		if errMsg != "" {
			t.Fatal(errMsg)
		}

		if !slices.Equal(got, tc.want) {
			t.Errorf("%v:\n%s\nwant\n%s", tc.args, strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
		}
	}
}

func TestCallHierarchy_OutgoingCallsIncludeInterfaceMethodsAndTheStandardLibrary(t *testing.T) {
	got, errMsg := callHierarchy(t, chainFiles(), map[string]any{"symbol": "Top", "direction": "outgoing", "depth": 3})
	if errMsg != "" {
		t.Fatal(errMsg)
	}

	want := []string{
		"example.com/ch/p Run at 17",
		"  example.com/ch/p Store.Save at 12 13",
		"example.com/ch/p Top at 18 (repeated)",
	}

	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	got, errMsg = callHierarchy(t, chainFiles(), map[string]any{"symbol": "Mem.Save", "direction": "outgoing", "depth": 2})
	if errMsg != "" {
		t.Fatal(errMsg)
	}

	if !slices.Equal(got, []string{"strings ToUpper at 9"}) {
		t.Errorf("outgoing of Save = %q", got)
	}
}

func TestCallHierarchy_RefusesWhatItCannotAnswer(t *testing.T) {
	for want, args := range map[string]map[string]any{
		"direction":  {"symbol": "Top", "direction": "sideways"},
		"not found":  {"symbol": "Nothing", "direction": "incoming"},
		"a function": {"symbol": "Store", "direction": "incoming"},
		"depth":      {"symbol": "Top", "direction": "incoming", "depth": -1},
	} {
		_, errMsg := callHierarchy(t, chainFiles(), args)
		if !strings.Contains(errMsg, want) {
			t.Errorf("%v: error %q, want one about %q", args, errMsg, want)
		}
	}
}

func TestCallHierarchy_AnInterfaceMethodIsASymbol(t *testing.T) {
	got, errMsg := callHierarchy(t, chainFiles(), map[string]any{"symbol": "Store.Save", "direction": "incoming"})
	if errMsg != "" {
		t.Fatal(errMsg)
	}

	if !slices.Equal(got, []string{"example.com/ch/p Run at 12 13"}) {
		t.Errorf("incoming = %q", got)
	}
}

func TestCallHierarchy_ANameOfSeveralFunctionsIsRefusedWithTheirPlaces(t *testing.T) {
	files := func() map[string]string {
		return map[string]string{
			"a/a.go":      "package a\n\ntype S struct{}\n\nfunc (S) M() {}\n\nfunc F() {}\n\nfunc init() { F() }\n\nfunc init() { S{}.M() }\n",
			"b/b.go":      "package b\n\ntype S struct{}\n\nfunc (S) M() {}\n\nfunc F() {}\n",
			"cmd/x/x.go":  "package main\n\nfunc main() {}\n",
			"cmd/y/y.go":  "package main\n\nfunc main() {}\n",
			"c/c_unix.go": "//go:build !windows\n\npackage c\n\nfunc Once() {}\n",
			"c/c_win.go":  "//go:build windows\n\npackage c\n\nfunc Once() {}\n",
		}
	}

	for symbol, places := range map[string][]string{
		"F":    {"a/a.go:7", "b/b.go:7"},
		"S.M":  {"a/a.go:5", "b/b.go:5"},
		"M":    {"a/a.go:5", "b/b.go:5"},
		"main": {"cmd/x/x.go:3", "cmd/y/y.go:3"},
		"init": {"a/a.go:9", "a/a.go:11"},
	} {
		_, errMsg := callHierarchy(t, files(), map[string]any{"symbol": symbol, "direction": "outgoing"})
		for _, place := range places {
			if !strings.Contains(errMsg, place) {
				t.Errorf("%s: want a refusal listing %s, got %q", symbol, place, errMsg)
			}
		}
	}

	for _, tc := range []struct {
		args map[string]any
		want []string
	}{
		{map[string]any{"symbol": "init", "file": "a/a.go", "line": 11}, []string{"example.com/ch/a S.M at 11"}},
		{map[string]any{"symbol": "init", "file": "a/a.go", "line": 9}, []string{"example.com/ch/a F at 9"}},
		{map[string]any{"symbol": "F", "package": "b"}, nil},
		// One function of two build configurations.
		{map[string]any{"symbol": "Once"}, nil},
	} {
		tc.args["direction"] = "outgoing"

		got, errMsg := callHierarchy(t, files(), tc.args)
		if errMsg != "" || !slices.Equal(got, tc.want) {
			t.Errorf("%v: %q %s, want %q", tc.args, got, errMsg, tc.want)
		}
	}
}

func TestCallHierarchy_SaysWhereCallsThroughOutsideInterfacesCount(t *testing.T) {
	files := map[string]string{
		"p/p.go": "package p\n\nimport \"io\"\n\ntype W struct{}\n\nfunc (W) Write([]byte) (int, error) { return 0, nil }\n\nfunc Here(w io.Writer) { w.Write(nil) }\n",
		"q/q.go": "package q\n\nimport \"io\"\n\nfunc There(w io.Writer) { w.Write(nil) }\n",
	}

	got, errMsg := callHierarchy(t, files, map[string]any{"symbol": "W.Write", "direction": "incoming"})
	if errMsg != "" || !slices.Equal(got, []string{"example.com/ch/p Here at 9"}) {
		t.Errorf("incoming = %q %s, want Here only", got, errMsg)
	}

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, files))
	defer sess.Close()

	tools, err := sess.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	const limit = "outside the workspace, such as io.Writer or error, count only in the method's own package"

	for _, tool := range tools.Tools {
		if tool.Name == "call_hierarchy" && !strings.Contains(tool.Description, limit) {
			t.Errorf("the description does not say that calls through interfaces %s", limit)
		}
	}
}
