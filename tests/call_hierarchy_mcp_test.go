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
