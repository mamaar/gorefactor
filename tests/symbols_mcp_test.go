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

type outlinedSymbol struct {
	Name     string           `json:"name"`
	Kind     string           `json:"kind"`
	Line     int              `json:"line"`
	Children []outlinedSymbol `json:"children"`
}

type outlinedPackage struct {
	Package string `json:"package"`
	Files   []struct {
		File    string           `json:"file"`
		Symbols []outlinedSymbol `json:"symbols"`
	} `json:"files"`
}

type foundSymbols struct {
	Symbols []struct {
		Name    string `json:"name"`
		Package string `json:"package"`
		Line    int    `json:"line"`
		Column  int    `json:"column"`
	} `json:"symbols"`
	Total     int  `json:"total"`
	Truncated bool `json:"truncated"`
}

// callSymbols calls a tool in a module of files and decodes its answer into out.
func callSymbols(t *testing.T, files map[string]string, tool string, args map[string]any, out any) string {
	t.Helper()

	files["go.mod"] = "module example.com/sym\n\ngo 1.22\n"
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, files))

	defer sess.Close()

	res, err := sess.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}

	if res.IsError {
		return errText(res)
	}

	err = json.Unmarshal([]byte(errText(res)), out)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	return ""
}

func TestPackageOutline_ListsEveryFileWithMembersNested(t *testing.T) {
	var out outlinedPackage

	errMsg := callSymbols(t, map[string]string{
		"a/a.go":           "package a\n\ntype T struct {\n\tName string\n}\n\nfunc (t T) M() {}\n\nvar V int = \"ill-typed\"\n",
		"a/a_test.go":      "package a_test\n\nfunc helper() {}\n",
		"a/win_windows.go": "package a\n\nfunc OnWindows() {}\n",
		"a/broken.go":      "package a\n\nfunc Broken() {\n\tx.\n}\n",
		"a/sub/sub.go":     "package sub\n\nfunc NotListed() {}\n",
	}, "package_outline", map[string]any{"package": "a"}, &out)
	if errMsg != "" {
		t.Fatal(errMsg)
	}

	var got []string

	for _, f := range out.Files {
		for _, s := range f.Symbols {
			got = append(got, fmt.Sprintf("%s %s %s %d", f.File[strings.LastIndex(f.File, "/")+1:], s.Name, s.Kind, s.Line))
			for _, c := range s.Children {
				got = append(got, fmt.Sprintf("  %s %s %d", c.Name, c.Kind, c.Line))
			}
		}
	}

	want := []string{
		"a.go T struct 3", "  Name field 4", "a.go (T).M method 7", "a.go V variable 9",
		"a_test.go helper function 3", "broken.go Broken function 3", "win_windows.go OnWindows function 3",
	}
	if out.Package != "example.com/sym/a" || !slices.Equal(got, want) {
		t.Errorf("%s:\n%s\nwant\n%s", out.Package, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestPackageOutline_RefusesAnUnknownPackage(t *testing.T) {
	var out outlinedPackage

	errMsg := callSymbols(t, map[string]string{"a/a.go": "package a\n"}, "package_outline", map[string]any{"package": "nope"}, &out)
	if !strings.Contains(errMsg, "nope") {
		t.Errorf("error = %q", errMsg)
	}
}

func TestSearchSymbols_FindsMembersAndSaysWhenTheListIsCut(t *testing.T) {
	var src strings.Builder

	src.WriteString("package a\n\ntype T struct{}\n\nfunc (T) Method() {}\n")

	for i := range 101 {
		fmt.Fprintf(&src, "\nfunc F%03d() {}\n", i)
	}

	files := func() map[string]string { return map[string]string{"a/a.go": src.String()} }

	var one foundSymbols

	errMsg := callSymbols(t, files(), "search_symbols", map[string]any{"query": "t.meth"}, &one)
	if errMsg != "" {
		t.Fatal(errMsg)
	}

	if len(one.Symbols) != 1 || one.Symbols[0].Name != "T.Method" || one.Symbols[0].Package != "example.com/sym/a" ||
		one.Symbols[0].Line != 5 || one.Symbols[0].Column != 10 || one.Total != 1 || one.Truncated {
		t.Errorf("found %+v", one)
	}

	var cut foundSymbols

	errMsg = callSymbols(t, files(), "search_symbols", map[string]any{"query": "f"}, &cut)
	if errMsg != "" {
		t.Fatal(errMsg)
	}

	if len(cut.Symbols) != 100 || cut.Total != 101 || !cut.Truncated {
		t.Errorf("%d symbols of %d, truncated %v", len(cut.Symbols), cut.Total, cut.Truncated)
	}
}
