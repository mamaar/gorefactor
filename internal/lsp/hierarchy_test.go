package lsp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// marked returns the position of the n'th byte of the first occurrence of
// text's part after "|" in content, the "|" not counted.
func marked(t *testing.T, content, text string) position {
	t.Helper()

	before, after, _ := strings.Cut(text, "|")

	i := strings.Index(content, before+after)
	if i < 0 {
		t.Fatalf("%q is not in the file", before+after)
	}

	return utf16Encoding.position([]byte(content), i+len(before))
}

// shown is "file:line name" for the text at a range, lines counted from 1.
func shown(t *testing.T, root, uri string, s span) string {
	t.Helper()

	path, err := pathOf(uri)
	if err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	from, err := utf16Encoding.offset(content, s.Start)
	if err != nil {
		t.Fatal(err)
	}

	to, err := utf16Encoding.offset(content, s.End)
	if err != nil {
		t.Fatal(err)
	}

	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) {
		rel = filepath.Base(path)
	}

	return fmt.Sprintf("%s:%d %s", rel, s.Start.Line+1, content[from:to])
}

// related is a module's files, asked about at places marked with "|".
type related struct {
	root  string
	files map[string]string
	c     *client
}

func serveRelated(t *testing.T, files map[string]string) *related {
	t.Helper()

	files["go.mod"] = "module example.com/a\n\ngo 1.22\n"
	r := &related{root: writeFiles(t, files), files: files, c: connect(t)}
	r.c.start(t, r.root)

	return r
}

func (r *related) at(t *testing.T, file, mark string) map[string]any {
	t.Helper()

	p := marked(t, r.files[file], mark)

	return at(filepath.Join(r.root, file), p.Line, p.Character)
}

func (r *related) implementations(t *testing.T, file, mark string) []string {
	t.Helper()

	var out []string
	for _, l := range decoded(t, r.c.ask(t, "textDocument/implementation", r.at(t, file, mark))) {
		out = append(out, shown(t, r.root, l.URI, l.Range))
	}

	slices.Sort(out)

	return out
}

const shapes = `package a

import "fmt"

type Shape interface {
	Area() int
	fmt.Stringer
}

type Named interface {
	Shape
	Name() string
}

type Sq struct{}

func (Sq) Area() int      { return 1 }
func (Sq) String() string { return "" }

type Circle struct{}

func (*Circle) Area() int      { return 1 }
func (*Circle) String() string { return "" }
func (*Circle) Name() string   { return "" }

type Boxed struct{ *Circle }

type List[E any] struct{}

func (List[E]) Area() int      { return 0 }
func (List[E]) String() string { return "" }

type Empty interface{}

type E struct{}

func (E) Error() string { return "" }
func (E) Unwrap() error  { return nil }

func use(s Shape, l List[int]) { _ = s.Area() + l.Area() }
`

// unnumbered sorts places, without the lines of the standard library's, which
// change with Go.
func unnumbered(places []string) []string {
	for i, l := range places {
		if strings.HasPrefix(l, "print.go") || strings.HasPrefix(l, "builtin.go") {
			file, name, _ := strings.Cut(l, " ")
			file, _, _ = strings.Cut(file, ":")
			places[i] = file + " " + name
		}
	}

	slices.Sort(places)

	return places
}

func TestServe_ImplementationsOfAnInterfaceAndOfAType(t *testing.T) {
	r := serveRelated(t, map[string]string{
		"a.go":      shapes,
		"a_test.go": "package a\n\ntype inTest struct{ Sq }\n",
		"b/b.go":    "package b\n\nimport \"example.com/a\"\n\ntype Other struct{ a.Sq }\n\nvar _ a.Shape = Other{}\n",
	})

	for mark, want := range map[string][]string{
		"type |Shape": {
			"a.go:10 Named", "a.go:15 Sq", "a.go:20 Circle", "a.go:26 Boxed", "a.go:28 List",
			"a_test.go:3 inTest", "b/b.go:5 Other",
		},
		"_ = s.|Area": {
			"a.go:17 Area", "a.go:22 Area", "a.go:30 Area",
		},
		"type |Sq":             {"a.go:5 Shape", "print.go:63 Stringer"},
		"func (*Circle) |Name": {"a.go:12 Name"},
		"func (Sq) |String":    {"print.go:64 String"},
		"type |Empty":          nil,
		"func (E) |Error":      {"builtin.go:308 Error"},
		"type |E struct":       {"builtin.go:307 error"},
		"func |use":            nil,
		"func (E) |Unwrap":     nil,
	} {
		got := unnumbered(r.implementations(t, "a.go", mark))
		want = unnumbered(want)

		if !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", mark, got, want)
		}
	}
}

func TestServe_ImplementationsAnswerForUnsavedTextWithErrorsAndNestedModules(t *testing.T) {
	r := serveRelated(t, map[string]string{
		"a.go":     "package a\n",
		"n/go.mod": "module example.com/n\n\ngo 1.22\n",
		"n/n.go":   "package n\n\ntype I interface{ M() }\n\ntype T struct{}\n\nfunc (T) M() {}\n",
	})
	path := filepath.Join(r.root, "a.go")
	// "𝄞é" before the name takes 6 bytes and 3 UTF-16 units.
	text := "package a\n\ntype I interface{ M() }\n\n/* 𝄞é */ type T struct{}\n\nfunc (T) M() {}\n\nfunc f() {\n\tx.\n}\n"

	r.c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path), "languageId": "go", "version": 1, "text": text},
	}})

	got := decoded(t, r.c.ask(t, "textDocument/implementation", at(path, 2, 5)))
	want := []location{{URI: uriOf(path), Range: span{position{4, 15}, position{4, 16}}}}

	if !slices.Equal(got, want) {
		t.Errorf("unsaved = %+v, want %+v", got, want)
	}

	if got := r.implementations(t, "n/n.go", "type |I "); !slices.Equal(got, []string{"n/n.go:5 T"}) {
		t.Errorf("nested module = %q", got)
	}
}

func result[T any](t *testing.T, r reply) T {
	t.Helper()

	var out T

	if r.Error != nil {
		t.Fatal(r.Error)
	}

	err := json.Unmarshal(r.Result, &out)
	if err != nil {
		t.Fatalf("%v: %s", err, r.Result)
	}

	return out
}

func (r *related) prepared(t *testing.T, method, file, mark string) []hierarchyItem {
	t.Helper()
	return result[[]hierarchyItem](t, r.c.ask(t, method, r.at(t, file, mark)))
}

func (r *related) item(t *testing.T, i hierarchyItem) string {
	t.Helper()
	return fmt.Sprintf("%s %d %s %s", i.Name, i.Kind, i.Detail, shown(t, r.root, i.URI, i.SelectionRange))
}

func (r *related) types(t *testing.T, method string, of hierarchyItem) (out []string, items []hierarchyItem) {
	t.Helper()

	items = result[[]hierarchyItem](t, r.c.ask(t, method, map[string]any{"item": of}))
	for _, i := range items {
		out = append(out, i.Name+" "+fmt.Sprint(i.Kind)+" "+i.Detail)
	}

	return out, items
}

func TestServe_TypeHierarchyListsSupertypesAndSubtypes(t *testing.T) {
	r := serveRelated(t, map[string]string{"a.go": shapes})

	items := r.prepared(t, "textDocument/prepareTypeHierarchy", "a.go", "use(s |Shape")
	if len(items) != 1 || r.item(t, items[0]) != "Shape 11 example.com/a a.go:5 Shape" {
		t.Fatalf("prepare = %+v", items)
	}

	got, _ := r.types(t, "typeHierarchy/subtypes", items[0])
	want := []string{
		"Boxed 5 example.com/a", "Circle 5 example.com/a", "List 5 example.com/a",
		"Named 11 example.com/a", "Sq 5 example.com/a",
	}

	if !slices.Equal(got, want) {
		t.Errorf("subtypes = %q, want %q", got, want)
	}

	got, supers := r.types(t, "typeHierarchy/supertypes", items[0])
	if !slices.Equal(got, []string{"Stringer 11 fmt"}) {
		t.Errorf("supertypes = %q", got)
	}

	// An item of another package can be asked about in turn.
	got, _ = r.types(t, "typeHierarchy/subtypes", supers[0])
	if !slices.Contains(got, "Sq 5 example.com/a") || !slices.Contains(got, "Shape 11 example.com/a") {
		t.Errorf("subtypes of Stringer = %q", got)
	}

	items = r.prepared(t, "textDocument/prepareTypeHierarchy", "a.go", "type |E struct")
	got, supers = r.types(t, "typeHierarchy/supertypes", items[0])

	if !slices.Equal(got, []string{"error 11 builtin"}) {
		t.Fatalf("supertypes of E = %q", got)
	}

	got, _ = r.types(t, "typeHierarchy/subtypes", supers[0])
	if !slices.Equal(got, []string{"E 5 example.com/a"}) {
		t.Errorf("subtypes of error = %q", got)
	}

	if items := r.prepared(t, "textDocument/prepareTypeHierarchy", "a.go", "func |use"); len(items) != 0 {
		t.Errorf("a function has no type hierarchy: %+v", items)
	}
}

const calling = `package a

import "strings"

type Store interface{ Save(string) }

type mem struct{}

func (mem) Save(s string) { strings.ToUpper(s) }

var seeded = seed()

func seed() int { run(mem{}); return len("") }

func run(s Store) {
	s.Save("a")
	func() {
		defer mem{}.Save("b")
		go helper[int](1)
	}()
	helper(2)
	f := helper[string]
	f("")
}

func helper[T any](T) { helper(0) }

/* 𝄞é */ func wide() { helper(0) }
`

// calls lists the calls of an item, each with the lines of its sites.
func (r *related) calls(t *testing.T, method string, of hierarchyItem) (out []string, items []hierarchyItem) {
	t.Helper()

	found := result[[]struct {
		From       *hierarchyItem `json:"from"`
		To         *hierarchyItem `json:"to"`
		FromRanges []span         `json:"fromRanges"`
	}](t, r.c.ask(t, method, map[string]any{"item": of}))

	for _, call := range found {
		item := call.From
		if item == nil {
			item = call.To
		}

		line := r.item(t, *item) + " at"
		for _, s := range call.FromRanges {
			line += fmt.Sprintf(" %d:%d", s.Start.Line+1, s.Start.Character)
		}

		out = append(out, line)
		items = append(items, *item)
	}

	return out, items
}

func TestServe_CallHierarchyListsCallersAndCallees(t *testing.T) {
	r := serveRelated(t, map[string]string{
		"a.go":      calling,
		"a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestRun(t *testing.T) { run(nil) }\n",
		"x_test.go": "package a_test\n\nfunc alone() { alone() }\n",
	})

	items := r.prepared(t, "textDocument/prepareCallHierarchy", "a.go", "func |run")
	if len(items) != 1 || r.item(t, items[0]) != "run 12 example.com/a • a.go a.go:15 run" {
		t.Fatalf("prepare = %+v", items)
	}

	got, _ := r.calls(t, "callHierarchy/incomingCalls", items[0])
	want := []string{
		"seed 12 example.com/a • a.go a.go:13 seed at 13:18",
		"TestRun 12 example.com/a • a_test.go a_test.go:5 TestRun at 5:29",
	}

	if !slices.Equal(got, want) {
		t.Errorf("incoming = %q, want %q", got, want)
	}

	got, callees := r.calls(t, "callHierarchy/outgoingCalls", items[0])
	want = []string{
		"Save 12 example.com/a • a.go a.go:5 Save at 16:3",
		"Save 12 example.com/a • a.go a.go:9 Save at 18:14",
		"helper 12 example.com/a • a.go a.go:26 helper at 19:5 21:1",
	}

	if !slices.Equal(got, want) {
		t.Fatalf("outgoing = %q, want %q", got, want)
	}

	// A method is called through the interface it satisfies too.
	got, _ = r.calls(t, "callHierarchy/incomingCalls", callees[1])
	want = []string{"run 12 example.com/a • a.go a.go:15 run at 16:3 18:14"}

	if !slices.Equal(got, want) {
		t.Errorf("incoming of mem.Save = %q, want %q", got, want)
	}

	got, _ = r.calls(t, "callHierarchy/incomingCalls", callees[2])
	want = []string{
		"run 12 example.com/a • a.go a.go:15 run at 19:5 21:1",
		"helper 12 example.com/a • a.go a.go:26 helper at 26:24",
		"wide 12 example.com/a • a.go a.go:28 wide at 28:24",
	}

	if !slices.Equal(got, want) {
		t.Errorf("incoming of helper = %q, want %q", got, want)
	}

	seed := r.prepared(t, "textDocument/prepareCallHierarchy", "a.go", "func |seed")
	got, _ = r.calls(t, "callHierarchy/incomingCalls", seed[0])

	if !slices.Equal(got, []string{"init 13 example.com/a • a.go a.go:11 seeded at 11:13"}) {
		t.Errorf("incoming of seed = %q", got)
	}

	// Into the standard library and on from there.
	saveCalls := r.prepared(t, "textDocument/prepareCallHierarchy", "a.go", "strings.|ToUpper")
	got, _ = r.calls(t, "callHierarchy/outgoingCalls", saveCalls[0])

	if len(got) == 0 || !strings.Contains(strings.Join(got, "\n"), "strings.go") {
		t.Errorf("outgoing of strings.ToUpper = %q", got)
	}

	// What the language declares has no body to look into.
	builtins := r.prepared(t, "textDocument/prepareCallHierarchy", "a.go", "return |len")
	if got, _ := r.calls(t, "callHierarchy/outgoingCalls", builtins[0]); len(got) != 0 {
		t.Errorf("outgoing of len = %q", got)
	}

	if items := r.prepared(t, "textDocument/prepareCallHierarchy", "a.go", "type |mem"); len(items) != 0 {
		t.Errorf("a type has no call hierarchy: %+v", items)
	}
}

func TestServe_CallHierarchyAnswersForUnsavedTextWithErrorsAndNestedModules(t *testing.T) {
	r := serveRelated(t, map[string]string{
		"a.go":     "package a\n\nfunc F() {}\n",
		"n/go.mod": "module example.com/n\n\ngo 1.22\n",
		"n/n.go":   "package n\n\nfunc N() { N() }\n",
	})
	path := filepath.Join(r.root, "a.go")
	r.files["a.go"] = "package a\n\nfunc F() {}\n\nfunc g() {\n\tF()\n\tx.\n}\n"
	r.c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path), "languageId": "go", "version": 1, "text": r.files["a.go"]},
	}})

	items := r.prepared(t, "textDocument/prepareCallHierarchy", "a.go", "func |F")

	found := result[[]struct {
		From hierarchyItem `json:"from"`
	}](t, r.c.ask(t, "callHierarchy/incomingCalls", map[string]any{"item": items[0]}))
	if len(found) != 1 || found[0].From.Name != "g" {
		t.Errorf("unsaved = %+v", found)
	}

	items = r.prepared(t, "textDocument/prepareCallHierarchy", "n/n.go", "func |N")
	got, _ := r.calls(t, "callHierarchy/incomingCalls", items[0])

	if !slices.Equal(got, []string{"N 12 example.com/n • n.go n/n.go:3 N at 3:11"}) {
		t.Errorf("nested = %q", got)
	}
}
