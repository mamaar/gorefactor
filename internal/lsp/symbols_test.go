package lsp

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func startHierarchical(t *testing.T, root string, hierarchical bool) *client {
	t.Helper()

	c := connect(t)

	r := c.ask(t, "initialize", map[string]any{
		"rootUri": uriOf(root),
		"capabilities": map[string]any{"textDocument": map[string]any{
			"documentSymbol": map[string]any{"hierarchicalDocumentSymbolSupport": hierarchical},
		}},
	})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	c.send(t, map[string]any{"method": "initialized", "params": map[string]any{}})

	return c
}

// outlined lists a file's symbols, a line each, children indented.
func outlined(t *testing.T, c *client, path string) []string {
	t.Helper()

	r := c.ask(t, "textDocument/documentSymbol", map[string]any{"textDocument": map[string]any{"uri": uriOf(path)}})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	var found []documentSymbol

	err := json.Unmarshal(r.Result, &found)
	if err != nil {
		t.Fatal(err)
	}

	var out []string

	var add func(indent string, symbols []documentSymbol)

	add = func(indent string, symbols []documentSymbol) {
		for _, s := range symbols {
			at := s.SelectionRange.Start
			out = append(out, fmt.Sprintf("%s%s %d %q %d:%d", indent, s.Name, s.Kind, s.Detail, at.Line, at.Character))
			add(indent+"  ", s.Children)
		}
	}
	add("", found)

	return out
}

const outlinedSource = `package a

const (
	One, _ = 1, 2
)

var V struct{ X int }

type List[E any] struct {
	head E
	*Base
}

func (l *List[E]) First() E { return l.head }

type I interface {
	Do(n int)
	fmt.Stringer
}

type F func()

/* 𝄞é */ func G(a int) error { return nil }

func _() {}
`

func TestServe_DocumentSymbolsNestMembersUnderTheirType(t *testing.T) {
	root, path := writeModule(t, outlinedSource)
	c := startHierarchical(t, root, true)

	want := []string{
		`One 14 "" 3:1`,
		`V 13 "struct{...}" 6:4`,
		`  X 8 "int" 6:14`,
		`List 23 "struct{...}" 8:5`,
		`  head 8 "E" 9:1`,
		`  Base 8 "*Base" 10:2`,
		`(*List[E]).First 6 "func() E" 13:18`,
		`I 11 "interface{...}" 15:5`,
		`  Do 6 "func(n int)" 16:1`,
		`  Stringer 8 "fmt.Stringer" 17:5`,
		`F 5 "func()" 20:5`,
		`G 12 "func(a int) error" 22:15`,
	}

	got := outlined(t, c, path)
	if !slices.Equal(got, want) {
		t.Errorf("symbols =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestServe_DocumentSymbolsAreOfTheUnsavedTextEvenWithErrors(t *testing.T) {
	root, path := writeModule(t, "package a\n")
	c := startHierarchical(t, root, true)
	testPath := filepath.Join(root, "a_test.go")

	for _, p := range []string{path, testPath} {
		c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
			"textDocument": map[string]any{"uri": uriOf(p), "languageId": "go", "version": 1,
				"text": "package a\n\nfunc F() {\n\tx.\n}\n\nvar V = undefined\n\ntype T struct {"},
		}})

		got := outlined(t, c, p)
		want := []string{`F 12 "func()" 2:5`, `V 13 "" 6:4`, `T 23 "struct{}" 8:5`}

		if !slices.Equal(got, want) {
			t.Errorf("%s: symbols = %q, want %q", filepath.Base(p), got, want)
		}
	}
}

func TestServe_DocumentSymbolsAreFlatForAClientWithoutNesting(t *testing.T) {
	root, path := writeModule(t, "package a\n\ntype T struct{ X int }\n")
	c := startHierarchical(t, root, false)

	r := c.ask(t, "textDocument/documentSymbol", map[string]any{"textDocument": map[string]any{"uri": uriOf(path)}})

	var found []symbolInformation

	err := json.Unmarshal(r.Result, &found)
	if err != nil {
		t.Fatal(err)
	}

	whole := span{position{2, 5}, position{2, 22}}
	field := span{position{2, 15}, position{2, 20}}
	want := []symbolInformation{
		{Name: "T", Kind: 23, Location: location{uriOf(path), whole}},
		{Name: "X", Kind: 8, Location: location{uriOf(path), field}, ContainerName: "T"},
	}

	if !slices.Equal(found, want) {
		t.Errorf("symbols = %+v, want %+v", found, want)
	}
}

func searched(t *testing.T, c *client, query string) []symbolInformation {
	t.Helper()

	r := c.ask(t, "workspace/symbol", map[string]any{"query": query})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	var found []symbolInformation

	err := json.Unmarshal(r.Result, &found)
	if err != nil {
		t.Fatal(err)
	}

	return found
}

func names(found []symbolInformation) []string {
	var out []string
	for _, s := range found {
		out = append(out, s.Name)
	}

	return out
}

func TestServe_WorkspaceSymbolsAreRankedByHowTheyMatch(t *testing.T) {
	root, path := writeModule(t, `package a

func Abcde()       {}
func ReadStream()  {}
func Rs()          {}
func Rsync()       {}
func Cursor()      {}
func HTTPRoundSet() {}

type Reader struct{ Size int }

func (r *Reader) Reset() {}
`)
	c := startHierarchical(t, root, true)

	for query, want := range map[string][]string{
		// exact, prefix, word starts, rest; a member by its own name
		"rs":       {"Rs", "Rsync", "ReadStream", "HTTPRoundSet", "Reader.Reset", "Cursor"},
		"Reader.r": {"Reader.Reset"},
		"nothing":  nil,
	} {
		got := names(searched(t, c, query))
		if !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", query, got, want)
		}
	}

	found := searched(t, c, "reset")
	want := symbolInformation{Name: "Reader.Reset", Kind: 6, ContainerName: "example.com/a",
		Location: location{uriOf(path), span{position{11, 17}, position{11, 22}}}}

	if len(found) != 1 || found[0] != want {
		t.Errorf("found %+v, want %+v", found, want)
	}
}

func TestServe_WorkspaceSymbolsCoverNestedModulesTestsAndUnsavedText(t *testing.T) {
	root := writeFiles(t, map[string]string{
		"go.mod":         "module example.com/a\n\ngo 1.22\n",
		"a.go":           "package a\n",
		"a_test.go":      "package a_test\n\nfunc needleInTest() {}\n",
		"win_windows.go": "package a\n\nfunc needleOnWindows() {}\n",
		"broken.go":      "package a\n\nfunc needleBroken() {\n\tx.\n}\n",
		"n/go.mod":       "module example.com/n\n\ngo 1.22\n",
		"n/n.go":         "package n\n\nfunc needleNested[T any]() {}\n",
	})

	path := filepath.Join(root, "a.go")
	c := startHierarchical(t, root, true)
	c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path), "languageId": "go", "version": 1, "text": "package a\n\nfunc needleUnsaved() {}\n"},
	}})

	got := names(searched(t, c, "needle"))
	slices.Sort(got)

	want := []string{"needleBroken", "needleInTest", "needleNested", "needleOnWindows", "needleUnsaved"}
	if !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
}

func TestServe_WorkspaceSymbolsStopAtAHundred(t *testing.T) {
	var src strings.Builder

	src.WriteString("package a\n")

	for i := range 120 {
		fmt.Fprintf(&src, "\nfunc F%03d() {}\n", i)
	}

	root, _ := writeModule(t, src.String())
	c := startHierarchical(t, root, true)

	got := names(searched(t, c, "f"))
	if len(got) != 100 || got[0] != "F000" || got[99] != "F099" {
		t.Errorf("%d symbols, from %v", len(got), got)
	}
}
