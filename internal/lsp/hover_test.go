package lsp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const hovered = `// Package a is hovered.
package a

import "fmt"

// Limit is the most.
const Limit = 1 << 4

// T holds.
type T struct {
	// Name of it.
	Name string ` + "`json:\"name\"`" + `
}

// M does.
func (t *T) M() {}

type W struct{ *T }

type List[E any] struct{ head E }

// First is the head.
func (l List[E]) First() E { return l.head }

// Id returns v.
func Id[V any](v V) V { return v }

func use(w W, l List[int]) {
	w.M()
	_ = w.Name
	_ = l.First()
	_ = Id(Limit)
	fmt.Println(len("𝄞é"), w)
}
`

// hoverAt returns the Markdown at the first byte of what in the line of text
// that holds where, or "" for null.
func hoverAt(t *testing.T, c *client, path, text, where, what string) string {
	t.Helper()

	r := c.ask(t, "textDocument/hover", placeOf(t, path, text, where, what))
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	if string(r.Result) == "null" {
		return ""
	}

	var h hover

	err := json.Unmarshal(r.Result, &h)
	if err != nil {
		t.Fatal(err)
	}

	return h.Contents.Value
}

// placeOf is the position of what within the first where of text.
func placeOf(t *testing.T, path, text, where, what string) map[string]any {
	t.Helper()

	i := strings.Index(text, where)
	if i < 0 || !strings.Contains(where, what) {
		t.Fatalf("no %q in %q", what, where)
	}

	p := utf16Encoding.position([]byte(text), i+strings.Index(where, what))

	return at(path, p.Line, p.Character)
}

// startMarkdown serves root to a client that shows Markdown.
func startMarkdown(t *testing.T, root string) *client {
	t.Helper()

	c := connect(t)

	r := c.ask(t, "initialize", map[string]any{
		"rootUri":      uriOf(root),
		"capabilities": map[string]any{"textDocument": map[string]any{"hover": map[string]any{"contentFormat": []string{"markdown", "plaintext"}}}},
	})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	return c
}

func write(t *testing.T, path, content string) {
	t.Helper()

	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(path, []byte(content), 0o644)
	if err != nil {
		t.Fatal(err)
	}
}

func contains(t *testing.T, name, got string, want ...string) {
	t.Helper()

	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s: %.600q lacks %q", name, got, w)
		}
	}
}

func TestServe_Hover(t *testing.T) {
	root, path := writeModule(t, hovered)
	c := startMarkdown(t, root)

	for _, tc := range []struct {
		where, what string
		want        []string
	}{
		{"const Limit", "Limit", []string{"```go\nconst Limit untyped int = 1 << 4 // 16\n```", "Limit is the most."}},
		{"type T struct", "T struct", []string{"type T struct {\n\t// Name of it.\n\tName string", "T holds."}},
		{"_ = w.Name", "Name", []string{"field Name string `json:\"name\"`", "Name of it."}},
		{"w.M()", "M", []string{"func (t *T) M()", "M does."}},
		{"l.First()", "First", []string{"func (l List[int]) First() int", "First is the head."}},
		{"Id(Limit)", "Id", []string{"func Id(v int) int // func[V any](v V) V", "Id returns v."}},
		{`import "fmt"`, `"fmt"`, []string{"package fmt", "Package fmt implements", "(https://pkg.go.dev/fmt)"}},
		{"fmt.Println", "Println", []string{"func fmt.Println(a ...any) (n int, err error)", "Println formats", "(https://pkg.go.dev/fmt#Println)"}},
		{"len(", "len", []string{"func len(v Type) int", "built-in", "(https://pkg.go.dev/builtin#len)"}},
		{"package a\n\nimport", "a\n", []string{"package a", "Package a is hovered."}},
		{"l List[int]) {", "l", []string{"var l List[int]"}},
	} {
		contains(t, tc.where, hoverAt(t, c, path, hovered, tc.where, tc.what), tc.want...)
	}

	// A comment and two keywords.
	for where, what := range map[string]string{"M does.": "does", "func use": "func", `import "fmt"`: "import"} {
		got := hoverAt(t, c, path, hovered, where, what)
		if got != "" {
			t.Errorf("hover at %q = %q", what, got)
		}
	}
}

func TestServe_HoverWithoutMarkdownIsPlainText(t *testing.T) {
	root, path := writeModule(t, hovered)
	c := connect(t)
	c.start(t, root)

	got := hoverAt(t, c, path, hovered, "w.M()", "M")
	if got != "func (t *T) M()\n\nM does." {
		t.Errorf("hover = %q", got)
	}
}

func TestServe_HoverKeepsADocCommentInItsPlace(t *testing.T) {
	// A fence of backticks in the code, and fences of both kinds and markup in the doc.
	source := "package a\n\n// ~~~\n//\n//   - ~~~\n//\n// ``` <b>x\nvar V = \"```\"\n\ntype T struct {\n\tS string // ``` end\n}\n"
	root, path := writeModule(t, source)
	c := startMarkdown(t, root)

	got := hoverAt(t, c, path, source, "var V", "V")
	contains(t, "var V", got, "```go\nvar V string\n```", `\~~~`, "- \\~~~", "\\`\\`\\` \\<b>x")

	got = hoverAt(t, c, path, source, "type T struct", "T struct")
	contains(t, "type T", got, "````go\ntype T struct {", "\n````")
}

func TestServe_HoverFollowsUnsavedBrokenTestAndNestedFiles(t *testing.T) {
	root, path := writeModule(t, "package a\n\nfunc F() {}\n")
	test := filepath.Join(root, "a_test.go")
	testSource := "package a_test\n\nimport \"example.com/a\"\n\n// Helper helps.\nfunc Helper() { a.F() }\n"
	nested := filepath.Join(root, "sub", "b.go")
	nestedSource := "package sub\n\n// G is nested.\nfunc G() {}\n"

	write(t, test, testSource)
	write(t, filepath.Join(root, "sub", "go.mod"), "module example.com/sub\n\ngo 1.22\n")
	write(t, nested, nestedSource)

	c := startMarkdown(t, root)

	contains(t, "test file", hoverAt(t, c, test, testSource, "func Helper", "Helper"), "func Helper()", "Helper helps.")
	contains(t, "nested module", hoverAt(t, c, nested, nestedSource, "func G", "G"), "func G()", "G is nested.")

	edited := "package a\n\n// F is new.\nfunc F(n int) {}\n\nfunc broken( {\n"
	c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path), "languageId": "go", "version": 1, "text": edited},
	}})

	contains(t, "unsaved, broken", hoverAt(t, c, path, edited, "func F", "F"), "func F(n int)", "F is new.")

	cut := "package a\n\nvar handler = func(n int) (*int"
	c.send(t, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path), "version": 2}, "contentChanges": []any{map[string]any{"text": cut}},
	}})
	contains(t, "cut off at the end", hoverAt(t, c, path, cut, "var handler", "handler"), "var handler")
}

func TestServe_TypeDefinition(t *testing.T) {
	source := "package a\n\ntype T struct{}\n\ntype List[E any] []E\n\n// 𝄞é\nfunc f(p []*T, l List[int]) (T, error) {\n\tswitch x := any(p).(type) {\n\tdefault:\n\t\t_ = x\n\t}\n\t_, _ = f(p, l)\n\tvar s = \"𝄞é\"; _ = s\n\treturn T{}, nil\n}\n"
	root, path := writeModule(t, source)
	c := startMarkdown(t, root)

	declaredT := location{URI: uriOf(path), Range: span{position{2, 5}, position{2, 6}}}
	declaredList := location{URI: uriOf(path), Range: span{position{4, 5}, position{4, 9}}}

	define := func(where, what string) []location {
		t.Helper()
		return decoded(t, c.ask(t, "textDocument/typeDefinition", placeOf(t, path, source, where, what)))
	}

	got := define("p []*T", "p")
	if len(got) != 1 || got[0] != declaredT {
		t.Errorf("slice of pointers: %+v, want %+v", got, declaredT)
	}

	got = define("_ = x", "x")
	if len(got) != 1 || !strings.HasSuffix(got[0].URI, "builtin.go") {
		t.Errorf("type switch variable: %+v, want any", got)
	}

	got = define("l List", "l")
	if len(got) != 1 || got[0] != declaredList {
		t.Errorf("generic: %+v, want %+v", got, declaredList)
	}

	got = define("f(p, l)", "f")
	if len(got) != 2 || got[0] != declaredT || !strings.HasSuffix(got[1].URI, "builtin.go") {
		t.Errorf("results: %+v", got)
	}

	got = define("_ = s", "s")
	if len(got) != 1 || !strings.HasSuffix(got[0].URI, "builtin.go") {
		t.Errorf("after a UTF-16 pair: %+v", got)
	}

	got = define("return", "return")
	if len(got) != 0 {
		t.Errorf("at a keyword: %+v", got)
	}
}

func TestServe_APackageClauseStandsForThePackage(t *testing.T) {
	root, path := writeModule(t, "package a\n")
	doc := filepath.Join(root, "doc.go")
	internal := filepath.Join(root, "a_test.go")
	external := filepath.Join(root, "x_test.go")
	importer := filepath.Join(root, "b", "b.go")

	write(t, doc, "// Package a is one.\npackage a\n")
	write(t, internal, "package a\n")
	write(t, external, "package a_test\n\nimport _ \"example.com/a\"\n")
	write(t, importer, "package b\n\nimport x \"example.com/a\"\n")

	c := startMarkdown(t, root)
	clause := at(path, 0, 8)
	name := func(file string, line int) location {
		return location{URI: uriOf(file), Range: span{position{line, 8}, position{line, 9}}}
	}

	got := decoded(t, c.ask(t, "textDocument/definition", clause))
	if len(got) != 1 || got[0] != name(doc, 1) {
		t.Errorf("definition = %+v, want the documented clause", got)
	}

	spec := func(file string, width int) location {
		return location{URI: uriOf(file), Range: span{position{2, 7}, position{2, 7 + width}}}
	}

	got = decoded(t, c.ask(t, "textDocument/references", clause))
	want := []location{name(path, 0), name(internal, 0), name(doc, 1), spec(importer, 17), spec(external, 17)}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("references = %+v, want %+v", got, want)
	}
}

func TestServe_AnswersInAnExternalTestPackage(t *testing.T) {
	root, path := writeModule(t, "package a\n\ntype T struct{}\n\nfunc Id[V any](v V) V { return v }\n")
	test := filepath.Join(root, "a_test.go")
	source := "package a_test\n\nimport \"example.com/a\"\n\nvar v a.T\n\nvar _ = a.Id(v)\n"
	write(t, test, source)

	c := startMarkdown(t, root)

	contains(t, "type of the package under test", hoverAt(t, c, test, source, "v a.T", "v"), "var v a.T")
	contains(t, "instance", hoverAt(t, c, test, source, "a.Id", "Id"), "func a.Id(v a.T) a.T // func[V any](v V) V")

	got := decoded(t, c.ask(t, "textDocument/references", placeOf(t, test, source, `"example.com/a"`, `"`)))
	if len(got) != 3 {
		t.Errorf("references to the import of %s = %+v, want the import and two uses", path, got)
	}
}

func TestServe_HoverInsideADependency(t *testing.T) {
	outside := t.TempDir()
	dep := "package dep\n\ntype Box struct{ V any }\n\nfunc Id[V any](v V) V { return v }\n\n" +
		"func use(boxes []Box) {\n\t_ = Id(1)\n\tswitch x := boxes[0].V.(type) {\n\tdefault:\n\t\t_ = x\n\t}\n}\n"

	write(t, filepath.Join(outside, "go.mod"), "module example.com/dep\n\ngo 1.22\n")
	write(t, filepath.Join(outside, "dep.go"), dep)

	root, _ := writeModule(t, "package a\n\nimport \"example.com/dep\"\n\nvar _ dep.Box\n")
	write(t, filepath.Join(root, "go.mod"), "module example.com/a\n\ngo 1.22\n\n"+
		"require example.com/dep v0.0.0\n\nreplace example.com/dep => "+outside+"\n")

	c := startMarkdown(t, root)
	path := filepath.Join(outside, "dep.go")

	contains(t, "instance", hoverAt(t, c, path, dep, "Id(1)", "Id"), "func Id(v int) int // func[V any](v V) V")
	contains(t, "type switch variable", hoverAt(t, c, path, dep, "x := boxes", "x"), "var x any")
}
