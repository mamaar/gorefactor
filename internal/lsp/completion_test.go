package lsp

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const completionTypes = `package a

import "strings"

type Base struct{ ID int }

func (Base) Describe() string { return "" }

// Config configures.
type Config struct {
	Base
	Name    string
	Retries int
	Verbose bool
	onDone  func()
}

// Validate checks c.
func (c *Config) Validate() error { return nil }

func (c Config) String() string { return c.Name }

type Handler func(name string, n int) error

type Shape interface {
	Area() float64
	Perimeter() float64
}

type Square struct{ side float64 }

func (Square) Area() float64      { return 0 }
func (Square) Perimeter() float64 { return 0 }

type Color int

const (
	Red Color = iota
	Green
)

func Register(h Handler) {}

func Paint(c Color) {}

func newConfig(name string) *Config { return &Config{Name: name} }

var defaultName = "x"

const maxRetries = 3

type List[T any] struct{ items []T }

func (l *List[T]) Push(v T) {}

func (l *List[T]) Len() int { return len(l.items) }

var _ = strings.ToUpper
`

var completionModule = map[string]string{
	"go.mod":   "module example.com/a\n\ngo 1.27\n",
	"types.go": completionTypes,
	"shapes/shapes.go": `package shapes

// Point is a place.
type Point struct {
	X, Y   int
	hidden int
}

// NewPoint returns the point at x, y.
func NewPoint(x, y int) Point { return Point{X: x, Y: y} }

func (p Point) Length() float64 { return 0 }

const Origin = 0

var secret = 1
`,
	"nested/go.mod":  "module example.com/nested\n\ngo 1.24\n",
	"nested/n.go":    "package nested\n\nfunc NestedOnly() {}\n",
	"nested/use.go":  "package nested\n",
	"c.go":           "package a\n",
	"c_test.go":      "package a\n",
	"ext_test.go":    "package a_test\n",
	"helper_test.go": "package a\n\nfunc testHelper() int { return 1 }\n",
	"broken.go":      "package a\n\nfunc broken() {\n\tif {\n}\n\nfunc afterBroken() {}\n",
}

// completionItem is an item of the list as a client reads it.
type completedItem struct {
	Label            string          `json:"label"`
	Kind             int             `json:"kind"`
	Detail           string          `json:"detail"`
	SortText         string          `json:"sortText"`
	FilterText       string          `json:"filterText"`
	InsertTextFormat int             `json:"insertTextFormat"`
	TextEdit         json.RawMessage `json:"textEdit"`
	Additional       []textEdit      `json:"additionalTextEdits"`
	Data             json.RawMessage `json:"data"`
}

type completed struct {
	Incomplete bool            `json:"isIncomplete"`
	Items      []completedItem `json:"items"`
}

func (l completed) labels() []string {
	var out []string
	for _, item := range l.Items {
		out = append(out, item.Label)
	}

	return out
}

// completing is a client of a server over completionModule, and what it asks
// for the list at ‸ in the unsaved text of a file.
func completing(t *testing.T, capabilities map[string]any) func(t *testing.T, file, text string) (completed, string, string) {
	t.Helper()

	return completingIn(t, completionModule, capabilities)
}

// completingIn is completing over the files of module.
func completingIn(t *testing.T, module map[string]string, capabilities map[string]any) func(t *testing.T, file, text string) (completed, string, string) {
	t.Helper()

	root := writeFiles(t, module)
	c := connect(t)
	r := c.ask(t, "initialize", map[string]any{"rootUri": uriOf(root), "capabilities": capabilities})

	if r.Error != nil {
		t.Fatal(r.Error)
	}

	c.send(t, map[string]any{"method": "initialized", "params": map[string]any{}})

	version := 0
	opened := make(map[string]bool)

	return func(t *testing.T, file, text string) (completed, string, string) {
		t.Helper()

		path := filepath.Join(root, file)
		at := strings.Index(text, "‸")
		text = strings.Replace(text, "‸", "", 1)

		version++

		if !opened[file] {
			opened[file] = true

			c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
				"textDocument": map[string]any{"uri": uriOf(path), "languageId": "go", "version": version, "text": text},
			}})
		} else {
			c.send(t, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
				"textDocument":   map[string]any{"uri": uriOf(path), "version": version},
				"contentChanges": []map[string]any{{"text": text}},
			}})
		}

		where := utf16Encoding.position([]byte(text), at)
		reply := c.ask(t, "textDocument/completion", map[string]any{
			"textDocument": map[string]any{"uri": uriOf(path)}, "position": where,
		})

		if reply.Error != nil {
			t.Fatal(reply.Error)
		}

		var list completed

		err := json.Unmarshal(reply.Result, &list)
		if err != nil {
			t.Fatalf("%v: %s", err, reply.Result)
		}

		return list, path, text
	}
}

// accepted is text once item is taken.
func accepted(t *testing.T, text string, item completedItem) string {
	t.Helper()

	var edit struct {
		NewText string `json:"newText"`
		Range   *span  `json:"range"`
		Insert  *span  `json:"insert"`
	}

	err := json.Unmarshal(item.TextEdit, &edit)
	if err != nil {
		t.Fatal(err)
	}

	if edit.Range == nil {
		edit.Range = edit.Insert
	}

	// Imports come before the word, and edits are made from the last.
	return edited(t, utf16Encoding, text, append(slices.Clone(item.Additional), textEdit{Range: *edit.Range, NewText: edit.NewText}))
}

// inF is a file of package a with body in a function.
func inF(body string) string {
	return "package a\n\nfunc f(c *Config, n int) (string, error) {\n\t" + body + "\n}\n"
}

func TestServe_Completion(t *testing.T) {
	ask := completing(t, map[string]any{})

	cases := []struct {
		name string
		file string // c.go unless set
		text string
		// first is the labels the list starts with, none that it is empty.
		first []string
		has   []string
		lacks []string
		// result is a line of the text once the first item is taken.
		result string
	}{
		{name: "fields and methods after a dot", text: inF("c.‸"), has: []string{"Name", "Retries", "Validate", "String", "Describe", "ID", "Base", "onDone"}},
		{name: "a prefix after a dot", text: inF("c.Ret‸"), first: []string{"Retries"}, result: "c.Retries"},
		{name: "a prefix in another case", text: inF("c.val‸"), first: []string{"Validate"}},
		{name: "letters of the name", text: inF("c.Vd‸"), first: []string{"Validate"}},
		{name: "a promoted field", text: inF("c.I‸"), first: []string{"ID"}},
		{name: "before the rest of the function", text: inF("c.Na‸\n\treturn \"\", nil"), first: []string{"Name"}},
		{name: "the type the variable has", text: inF("var s string = c.‸"), first: []string{"Name"}},
		{name: "the type of what is assigned", text: inF("n = c.‸"), first: []string{"Retries"}},
		{name: "the result asked for", text: inF("return c.‸"), has: []string{"Name", "String"}, first: []string{"Name"}},
		{name: "a call of what follows", text: inF("err := c.‸()\n\t_ = err"), lacks: []string{}, has: []string{"Validate"}},
		{name: "an error result", text: inF("var err error = c.‸()"), first: []string{"Validate"}},
		{name: "the parameter's name", text: inF("newConfig(c.‸"), first: []string{"Name"}},
		{name: "a condition", text: inF("if c.‸"), first: []string{"Verbose"}},
		{name: "a condition with a block", text: inF("if c.‸ {\n\t}"), first: []string{"Verbose"}},
		{name: "a method value", text: inF("var h func() error = c.‸"), first: []string{"Validate"}},
		{name: "a name in scope", text: inF("count := 1\n\tcou‸"), first: []string{"count"}},
		{name: "the nearer name", text: inF("value := 1\n\t{\n\t\tvalid := 2\n\t\t_ = va‸"), first: []string{"valid", "value"}},
		{name: "not what is declared later", text: inF("_ = lat‸\n\tlater := 1"), lacks: []string{"later"}},
		{name: "a parameter of the type", text: inF("var x *Config = ‸"), first: []string{"c"}},
		{name: "a constant of the type", text: inF("Paint(‸"), first: []string{"Green", "Red"}},
		{name: "a function whose result fits", text: inF("var x *Config = new‸"), first: []string{"newConfig"}, result: "var x *Config = newConfig"},
		{name: "a package level name", text: inF("maxR‸"), first: []string{"maxRetries"}},
		{name: "a predeclared name", text: inF("var x []by‸"), first: []string{"byte"}},
		{name: "nil for a pointer", text: inF("var x *Config = ni‸"), first: []string{"nil"}},
		{name: "a keyword", text: inF("ret‸"), first: []string{"return"}},
		{name: "another keyword", text: inF("for {\n\t\tcont‸\n\t}"), first: []string{"continue"}},
		{name: "else", text: inF("if n > 0 {\n\t} el‸"), first: []string{"else"}},
		{name: "keywords at the top", text: "package a\n\nfu‸\n", first: []string{"func"}},
		{name: "the value of a map type", text: inF("_ = map[string]‸{}"), has: []string{"string", "Config"}},
		{name: "the key of a map type", text: inF("_ = map[‸]string{}"), has: []string{"string", "Config"}},
		{name: "predeclared types before the package's", text: "package a\n\nvar x ‸\n", first: []string{"any", "bool"}},
		{name: "types only in a type", text: inF("var x Con‸"), first: []string{"Config"}, lacks: []string{"c"}},
		{name: "a parameter type", text: "package a\n\nfunc g(x Sha‸) {}\n", first: []string{"Shape"}},
		{name: "a field type", text: "package a\n\ntype T struct {\n\tc Col‸\n}\n", first: []string{"Color"}},
		{name: "no name for a new declaration", text: "package a\n\nfunc Con‸() {}\n", first: []string{}},
		{name: "a field of a literal", text: inF("_ = Config{Na‸"), first: []string{"Name"}, result: "_ = Config{Name: "},
		{name: "the fields not yet set", text: inF("_ = &Config{Name: \"\", ‸}"), first: []string{"Base", "Retries", "Verbose", "onDone"}, lacks: []string{"Name"}},
		{name: "a field of an elided literal", text: inF("_ = []Config{{Verb‸}}"), first: []string{"Verbose"}},
		{name: "the value of a field", text: inF("_ = Config{Retries: ‸}"), first: []string{"maxRetries", "n"}},
		{name: "a promoted key", text: inF("_ = Config{I‸"), first: []string{"ID"}},
		{name: "a package before a dot", text: inF("strin‸.ToUpper(\"\")"), first: []string{"strings"}},
		{name: "members of a package", text: inF("strings.ToUp‸"), first: []string{"ToUpper", "ToUpperSpecial"}},
		{name: "a package not imported", text: inF("strconv.Itoa‸"), first: []string{"Itoa"}, result: "import \"strconv\""},
		{name: "a package of the module not imported", text: inF("shapes.NewP‸"), first: []string{"NewPoint"}, result: "import \"example.com/a/shapes\""},
		{name: "no unexported names of a package", text: inF("shapes.‸"), lacks: []string{"secret", "hidden"}, has: []string{"Point", "Origin"}},
		{name: "a package by its name", text: inF("strco‸"), first: []string{"strconv"}, result: "import \"strconv\""},
		{name: "types of a package", text: "package a\n\nimport \"strings\"\n\nvar _ strings.Bu‸\n", first: []string{"Builder"}},
		{name: "a func literal", text: inF("Register(‸"), first: []string{"func(name string, n int) error {}"}},
		{name: "a generic type's methods", text: inF("var l List[int]\n\tl.Pu‸"), first: []string{"Push"}},
		{name: "methods of an instance", text: inF("var l List[string]\n\tn = l.‸"), first: []string{"Len"}},
		{name: "an interface's methods", text: inF("var s Shape\n\ts.Ar‸"), first: []string{"Area"}},
		{name: "a method expression", text: inF("_ = Square.Per‸"), first: []string{"Perimeter"}},
		{name: "a type switch variable", text: inF("var a any = c\n\tswitch v := a.(type) {\n\tcase *Config:\n\t\tv.Retr‸\n\t}"), first: []string{"Retries"}},
		{name: "a case of a type switch", text: inF("var s Shape\n\tswitch s.(type) {\n\tcase Squ‸"), first: []string{"Square"}},
		{name: "a closure's parameter", text: inF("Register(func(label string, m int) error {\n\t\treturn lab‸\n\t})"), first: []string{"label"}},
		{name: "a range variable", text: inF("for index := range 3 {\n\t\tind‸"), first: []string{"index"}},
		{name: "after a call", text: inF("newConfig(\"\").Nam‸"), first: []string{"Name"}},
		{name: "after an index", text: inF("var all []*Config\n\tall[0].Verb‸"), first: []string{"Verbose"}},
		{name: "in an unfinished call", text: inF("println(c.Name, c.Retr‸"), first: []string{"Retries"}},
		{name: "under an unfinished block", text: inF("if n > 0 {\n\t\tc.Retr‸"), first: []string{"Retries"}},
		{name: "a label", text: inF("outer:\n\tfor {\n\t\tbreak ou‸\n\t}"), first: []string{"outer"}},
		{name: "in a test", file: "c_test.go", text: "package a\n\nfunc g() {\n\ttestH‸\n}\n", first: []string{"testHelper"}},
		{name: "not test names outside tests", text: inF("testH‸"), lacks: []string{"testHelper"}},
		{name: "in an external test", file: "ext_test.go", text: "package a_test\n\nimport \"example.com/a\"\n\nfunc g() {\n\ta.Regi‸\n}\n", first: []string{"Register"}},
		{name: "in a nested module", file: "nested/use.go", text: "package nested\n\nfunc g() {\n\tNested‸\n}\n", first: []string{"NestedOnly"}},
		{name: "after a broken function elsewhere", text: inF("afterB‸"), first: []string{"afterBroken"}},
		{name: "after UTF-16 text", text: inF("_ = \"𝄞é\" + c.Na‸"), first: []string{"Name"}, result: "_ = \"𝄞é\" + c.Name"},
		{name: "in the middle of a name", text: inF("c.Ret‸ries = 1"), first: []string{"Retries"}, result: "c.Retries = 1"},
		{name: "before parentheses", text: inF("c.Val‸()"), first: []string{"Validate"}, result: "c.Validate()"},
		{name: "an import path", text: "package a\n\nimport \"example.com/a/sh‸\"\n", first: []string{"example.com/a/shapes"}, result: "import \"example.com/a/shapes\""},
		{name: "a standard import path", text: "package a\n\nimport (\n\t\"encoding/js‸\"\n)\n", first: []string{"encoding/json"}, result: "\t\"encoding/json\""},
		{name: "a package clause", file: "shapes/new.go", text: "package sh‸", first: []string{"shapes"}},
		{name: "after defer", text: inF("defer c.Val‸"), first: []string{"Validate"}},
		{name: "a name after go", text: inF("go newC‸"), first: []string{"newConfig"}},
		{name: "the start of an if", text: inF("if err := c.Val‸"), first: []string{"Validate"}},
		{name: "a call at the start of an if", text: inF("if x := newConfig(c.Na‸)"), first: []string{"Name"}},
		{name: "the start of an if before other lines", text: inF("if err := c.Val‸\n\treturn \"\", nil"), first: []string{"Validate"}},
		{name: "the start of a switch", text: inF("switch k := c.Na‸"), first: []string{"Name"}},
		{name: "the start of a for", text: inF("for i := c.Ret‸"), first: []string{"Retries"}},
		{name: "what a for ranges over", text: inF("for i, x := range c.Na‸"), first: []string{"Name"}},
		{name: "the condition of a for", text: inF("for i := 0; i < c.Ret‸"), first: []string{"Retries"}},
		{name: "a key on a line without its comma", text: inF("_ = &Config{\n\t\tName: \"\",\n\t\tRet‸\n\t}"), first: []string{"Retries"}},
		{name: "a value on a line without its comma", text: inF("_ = &Config{\n\t\tName: c.Na‸\n\t}"), first: []string{"Name"}},
		{name: "an open row of a table", text: inF("_ = []Config{\n\t\t{Name: \"\", Ret‸\n\t\t{Name: \"\"},\n\t}"), first: []string{"Retries"}},
		{name: "the key of a map not closed", text: inF("m := map[str‸"), first: []string{"string"}},
		{name: "a name typed in full", text: inF("id := n\n\tidx := 2\n\tprintln(idx, idx)\n\tx := id‸"), first: []string{"id", "idx"}, result: "x := id"},
		{name: "a type typed in full", text: "package a\n\ntype Item struct{}\n\ntype ItemList []Item\n\nvar _, _ ItemList\n\nfunc g(i Item‸) {}\n", first: []string{"Item"}},
		{name: "a keyword typed in full", text: inF("returns := n\n\treturn‸"), first: []string{"return"}},
		{name: "case in an empty switch", text: inF("switch n {\n\tca‸\n\t}"), first: []string{"case"}, lacks: []string{"cap", "clear"}},
		{name: "case in an empty select", text: inF("select {\n\tca‸\n\t}"), first: []string{"case"}, lacks: []string{"cap"}},
		{name: "default in an empty type switch", text: inF("var a any\n\tswitch a.(type) {\n\tde‸\n\t}"), first: []string{"default"}, lacks: []string{"delete"}},
		{name: "a name in the first clause", text: inF("switch n {\n\tcase 1:\n\t\tca‸\n\t}"), has: []string{"cap"}},
		{name: "a member above an unclosed call", text: inF("x := strings.ToUp‸\n\ty := newConfig("), first: []string{"ToUpper"}},
		{name: "a dot above an unclosed call", text: inF("x := strings.‸\n\ty := newConfig("), has: []string{"ToUpper"}},
		{name: "a dot above an unfinished if", text: inF("x := strings.‸\n\tif err"), has: []string{"ToUpper"}},
		{name: "a dot above an unfinished statement", text: inF("x := strings.‸\n\ty :="), has: []string{"ToUpper"}},
		{name: "a dot above an unfinished selector", text: inF("x := c.‸\n\ty := c."), has: []string{"Name"}},
		{name: "a member above lines that take it with them", text: inF("for {\n\t\tswitch {\n\t\tcase true:\n\t\t\tx := strings.ToUp‸\n\t\t\t:= 1"), first: []string{"ToUpper"}},
		{name: "a member above two unfinished lines", text: inF("x := strings.ToUp‸\n\ty := c.\n\t.Foo()"), first: []string{"ToUpper"}},
		{name: "nothing in a comment", text: inF("// c.‸"), first: []string{}},
		{name: "nothing in a block comment", text: inF("/* c.‸ */"), first: []string{}},
		{name: "nothing in a string", text: inF("_ = \"c.‸\""), first: []string{}},
		{name: "nothing in an open string", text: inF("_ = \"c.‸"), first: []string{}},
		{name: "nothing in a number", text: inF("_ = 1.‸"), first: []string{}},
		{name: "nothing for a new variable", text: "package a\n\nvar Con‸ = 1\n", first: []string{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := tc.file
			if file == "" {
				file = "c.go"
			}

			list, _, text := ask(t, file, tc.text)
			labels := list.labels()

			switch {
			case tc.first != nil && len(tc.first) == 0:
				if len(labels) > 0 {
					t.Fatalf("got %q, want nothing", labels)
				}
			case len(tc.first) > 0:
				if len(labels) < len(tc.first) || !slices.Equal(labels[:len(tc.first)], tc.first) {
					t.Fatalf("got %q, want first %q", head5(labels), tc.first)
				}
			}

			for _, want := range tc.has {
				if !slices.Contains(labels, want) {
					t.Errorf("%q lacks %q", labels, want)
				}
			}

			for _, unwanted := range tc.lacks {
				if slices.Contains(labels, unwanted) {
					t.Errorf("%q has %q", labels, unwanted)
				}
			}

			if tc.result == "" {
				return
			}

			got := accepted(t, text, list.Items[0])
			if !slices.Contains(strings.Split(got, "\n"), tc.result) && !strings.Contains(got, "\t"+tc.result+"\n") {
				t.Errorf("taking %q gives\n%s\nwant the line %q", list.Items[0].Label, got, tc.result)
			}
		})
	}
}

func TestServe_CompletionFuncLiteralIsRightByItself(t *testing.T) {
	completionModule := maps.Clone(completionModule)
	completionModule["does/does.go"] = `package does

import (
	"context"
	"net/url"
)

type opts struct{}

type Public struct{}

func Do(f func(ctx context.Context) error) {}

func Configure(f func(o *opts)) {}

func Get(f func(u *url.URL)) {}

func Both(f func(context.Context, *url.URL)) {}

func Own(f func(p []map[string]Public)) {}
`
	ask := completingIn(t, completionModule, map[string]any{})
	in := func(body string) string {
		return "package a\n\nimport \"example.com/a/does\"\n\nfunc f() {\n\t" + body + "\n}\n"
	}

	for name, tt := range map[string]struct {
		body    string
		literal string // none when empty
		imports string
	}{
		"imports what its types name":      {"does.Do(‸", "func(ctx context.Context) error {}", "import \"context\""},
		"a type of the imported package":   {"does.Own(‸", "func(p []map[string]does.Public) {}", ""},
		"none for an unexported type":      {"does.Configure(‸", "", ""},
		"none where the name is shadowed":  {"url := 1\n\t_ = url\n\tdoes.Get(‸", "", ""},
		"none that needs several imports":  {"does.Both(‸", "", ""},
		"imports under the package's name": {"does.Get(‸", "func(u *url.URL) {}", "import \"net/url\""},
	} {
		t.Run(name, func(t *testing.T) {
			list, _, text := ask(t, "c.go", in(tt.body))

			var literals []completedItem

			for _, item := range list.Items {
				if strings.HasPrefix(item.Label, "func(") {
					literals = append(literals, item)
				}
			}

			if tt.literal == "" {
				if len(literals) > 0 {
					t.Fatalf("got %q, want no literal", literals[0].Label)
				}

				return
			}

			if len(literals) != 1 || literals[0].Label != tt.literal {
				t.Fatalf("got %q, want %q first", head5(list.labels()), tt.literal)
			}

			got := accepted(t, text, literals[0])
			if tt.imports != "" && !strings.Contains(got, "\n"+tt.imports+"\n") {
				t.Errorf("taking it gives\n%s\nwant the line %q", got, tt.imports)
			}

			if tt.imports == "" && len(literals[0].Additional) > 0 {
				t.Errorf("adds %v", literals[0].Additional)
			}
		})
	}
}

func head5(labels []string) []string { return labels[:min(5, len(labels))] }

func TestServe_CompletionUsesWhatTheClientSupports(t *testing.T) {
	text := inF("newConf‸")

	plain := completing(t, map[string]any{})
	list, _, _ := plain(t, "c.go", text)

	first := list.Items[0]
	if first.InsertTextFormat == 2 || strings.Contains(string(first.TextEdit), "$") {
		t.Errorf("without snippets: %s", first.TextEdit)
	}

	rich := completing(t, map[string]any{"textDocument": map[string]any{"completion": map[string]any{
		"completionItem": map[string]any{"snippetSupport": true, "insertReplaceSupport": true, "documentationFormat": []string{"markdown"}},
	}}})
	list, _, text = rich(t, "c.go", text)

	got, want := accepted(t, text, list.Items[0]), "newConfig(${1:name})"
	if !strings.Contains(got, want) {
		t.Errorf("with snippets:\n%s\nwant %q", got, want)
	}

	// A name with parentheses after it gets no others.
	list, _, text = rich(t, "c.go", inF("newConf‸(\"\")"))

	got = accepted(t, text, list.Items[0])
	if !strings.Contains(got, "newConfig(\"\")") {
		t.Errorf("before parentheses:\n%s", got)
	}

	var edit struct{ Insert, Replace *span }

	list, _, _ = rich(t, "c.go", inF("newC‸onf"))

	err := json.Unmarshal(list.Items[0].TextEdit, &edit)
	if err != nil {
		t.Fatal(err)
	}

	if edit.Insert == nil || edit.Replace == nil || edit.Replace.End.Character != edit.Insert.End.Character+3 {
		t.Errorf("in a name: %s", list.Items[0].TextEdit)
	}
}

func TestServe_CompletionKeepsItsOrderForTheClientAndSaysWhenItIsCut(t *testing.T) {
	ask := completing(t, map[string]any{})
	list, _, _ := ask(t, "c.go", "package a\n\nimport \"os\"\n\nfunc f() {\n\tos.‸\n}\n")

	if !list.Incomplete || len(list.Items) != 100 {
		t.Errorf("%d items, incomplete %v; want a cut list", len(list.Items), list.Incomplete)
	}

	for i, item := range list.Items {
		if item.FilterText == "" || i > 0 && item.SortText <= list.Items[i-1].SortText {
			t.Fatalf("item %d: filterText %q, sortText %q", i, item.FilterText, item.SortText)
		}
	}
}

func TestServe_CompletionResolvesTheDocumentation(t *testing.T) {
	root := writeFiles(t, completionModule)
	c := connect(t)
	c.start(t, root)

	path := filepath.Join(root, "c.go")
	text := inF("c.Valid‸")
	at := strings.Index(text, "‸")
	text = strings.Replace(text, "‸", "", 1)

	c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path), "languageId": "go", "version": 1, "text": text},
	}})

	r := c.ask(t, "textDocument/completion", map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)}, "position": utf16Encoding.position([]byte(text), at),
	})

	var list struct{ Items []map[string]any }

	err := json.Unmarshal(r.Result, &list)
	if err != nil || len(list.Items) == 0 {
		t.Fatalf("%v: %s", err, r.Result)
	}

	r = c.ask(t, "completionItem/resolve", list.Items[0])

	var item struct {
		Label         string
		Documentation struct{ Value string }
	}

	err = json.Unmarshal(r.Result, &item)
	if err != nil {
		t.Fatalf("%v: %s", err, r.Result)
	}

	if item.Label != "Validate" || !strings.Contains(item.Documentation.Value, "Validate checks c.") {
		t.Errorf("resolved %+v", item)
	}
}
