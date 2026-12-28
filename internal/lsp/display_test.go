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

// display is a client of a module whose documents the test names, each with its
// text, which only the client has unless it is also in the module's files.
type display struct {
	*client

	t       *testing.T
	root    string
	texts   map[string]string
	version int
}

// show writes files to a module and connects a client with capabilities to it.
func show(t *testing.T, files map[string]string, capabilities map[string]any, options any) *display {
	t.Helper()

	root := t.TempDir()

	if files["go.mod"] == "" {
		files["go.mod"] = "module example.com/a\n\ngo 1.27\n"
	}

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

	s := &display{client: connect(t), t: t, root: root, texts: files}

	r := s.ask(t, "initialize", map[string]any{"rootUri": uriOf(root), "capabilities": capabilities, "initializationOptions": options})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	s.send(t, map[string]any{"method": "initialized", "params": map[string]any{}})

	return s
}

func (s *display) uri(name string) string { return uriOf(filepath.Join(s.root, name)) }

// edit makes text the unsaved text of the document name.
func (s *display) edit(name, text string) {
	s.t.Helper()
	s.texts[name] = text
	s.version++
	s.send(s.t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
		"textDocument": map[string]any{"uri": s.uri(name), "languageId": "go", "version": s.version, "text": text},
	}})
}

// place is where mark, written text|text, is in the document name.
func (s *display) place(name, mark string) position {
	s.t.Helper()

	before, after, ok := strings.Cut(mark, "|")
	i := strings.Index(s.texts[name], before+after)

	if !ok || i < 0 {
		s.t.Fatalf("%q is not in %s", mark, name)
	}

	return utf16Encoding.position([]byte(s.texts[name]), i+len(before))
}

// text is what r covers of the document name.
func (s *display) text(name string, r span) string {
	s.t.Helper()

	content := []byte(s.texts[name])

	from, errFrom := utf16Encoding.offset(content, r.Start)
	to, errTo := utf16Encoding.offset(content, r.End)

	if errFrom != nil || errTo != nil || from > to {
		s.t.Fatalf("no range %+v in %s", r, name)
	}

	return string(content[from:to])
}

// result decodes the answer to method with params into out.
func (s *display) result(method string, params map[string]any, out any) {
	s.t.Helper()

	r := s.ask(s.t, method, params)
	if r.Error != nil {
		s.t.Fatalf("%s: %v", method, r.Error)
	}

	err := json.Unmarshal(r.Result, out)
	if err != nil {
		s.t.Fatalf("%s: %v: %s", method, err, r.Result)
	}
}

func (s *display) document(name string) map[string]any {
	return map[string]any{"textDocument": map[string]any{"uri": s.uri(name)}}
}

func (s *display) at(name, mark string) map[string]any {
	params := s.document(name)
	params["position"] = s.place(name, mark)

	return params
}

// highlights lists each highlight as line:text kind.
func (s *display) highlights(name, mark string) []string {
	s.t.Helper()

	var found []documentHighlight

	s.result("textDocument/documentHighlight", s.at(name, mark), &found)

	out := make([]string, len(found))
	for i, h := range found {
		out[i] = fmt.Sprintf("%d:%s %s", h.Range.Start.Line, s.text(name, h.Range), []string{"", "text", "read", "write"}[h.Kind])
	}

	return out
}

func wants(t *testing.T, what string, got, want []string) {
	t.Helper()

	if !slices.Equal(got, want) {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

const highlighted = `package a

import "strings"

type pair[T any] struct{ first, second T }

func (p *pair[T]) swap() { p.first, p.second = p.second, p.first }

func count(words []string) (total int, err error) {
	seen := map[string]bool{}
outer:
	for _, w := range words {
		switch {
		case w == "":
			break
		case seen[w]:
			continue
		case strings.HasPrefix(w, "x"):
			break outer
		}
		seen[w] = true
		total++
	}
	_ = pair[int]{first: total}
	return total, nil
}

func kind(v any) string {
	switch x := v.(type) {
	case int:
		return fmt(x)
	case string:
		return x
	}
	return ""
}

func fmt(int) string { return "𝄞é" + fmt(1) }
`

func TestServe_HighlightsTellReadsFromWrites(t *testing.T) {
	s := show(t, map[string]string{"a.go": highlighted}, nil, nil)

	wants(t, "a variable", s.highlights("a.go", "see|n := "), []string{"9:seen write", "15:seen read", "20:seen read"})
	wants(t, "a field of a generic type", s.highlights("a.go", "p.fir|st, p"), []string{
		"4:first text", "6:first write", "6:first read", "23:first write",
	})
	wants(t, "a named result", s.highlights("a.go", "(tot|al int"), []string{"8:total text", "21:total write", "23:total read", "24:total text"})
	wants(t, "the func keyword", s.highlights("a.go", "fu|nc count"), []string{"8:func text", "24:return total, nil text"})
	wants(t, "the loop keyword", s.highlights("a.go", "f|or _, w"), []string{"11:for text", "16:continue text", "18:break outer text"})
	wants(t, "a break of the switch", s.highlights("a.go", "bre|ak\n"), []string{"12:switch text", "14:break text"})
	wants(t, "an import", s.highlights("a.go", `"str|ings"`), []string{`2:"strings" text`, "17:strings text"})
	wants(t, "the variable of a type switch", s.highlights("a.go", "fmt(|x)"), []string{"28:x write", "30:x read", "32:x read"})
	// The columns after 𝄞é count UTF-16 units.
	wants(t, "after wide characters", s.highlights("a.go", `func f|mt(int)`), []string{"30:fmt text", "37:fmt text", "37:fmt text"})
}

func TestServe_HighlightsPairVerbsWithArguments(t *testing.T) {
	s := show(t, map[string]string{"a.go": `package a

import "fmt"

func f(w, n int, s string) {
	fmt.Printf("é%d and %*s, %[1]v%%", n, w, s)
}
`}, nil, nil)

	wants(t, "a verb", s.highlights("a.go", "é%|d"), []string{"5:%d write", "5:%[1]v write", "5:n read"})
	wants(t, "a width", s.highlights("a.go", "%|*s"), []string{"5:* write", "5:w read"})
	wants(t, "an argument", s.highlights("a.go", "w, |s)"), []string{"4:s text", "5:s write", "5:s read"})
}

func TestServe_HighlightsFollowUnsavedAndBrokenText(t *testing.T) {
	s := show(t, map[string]string{
		"a.go":             "package a\n",
		"a_test.go":        "package a\n",
		"nested/go.mod":    "module example.com/nested\n\ngo 1.27\n",
		"nested/nested.go": "package nested\n",
	}, nil, nil)

	s.edit("a.go", "package a\n\nfunc f() {\n\tn := 1\n\tn = 2\n\tg(n,\n}\n\nfunc g(...int) {}\n")
	wants(t, "a file with a syntax error", s.highlights("a.go", "|n := "), []string{"3:n write", "4:n write", "5:n read"})

	s.edit("a_test.go", "package a\n\nfunc h() { v := 1; _ = v }\n")
	wants(t, "a test file", s.highlights("a_test.go", "_ = |v"), []string{"2:v write", "2:v read"})

	s.edit("nested/nested.go", "package nested\n\nfunc h() { v := 1; _ = v }\n")
	wants(t, "a nested module", s.highlights("nested/nested.go", "_ = |v"), []string{"2:v write", "2:v read"})
}

// help is the signature display at mark, "" for none.
func (s *display) help(name, mark string, trigger int) string {
	s.t.Helper()

	params := s.at(name, mark)
	params["context"] = map[string]any{"triggerKind": trigger}

	var found *signatureHelp

	s.result("textDocument/signatureHelp", params, &found)

	if found == nil {
		return ""
	}

	info := found.Signatures[0]
	out := info.Label

	if found.ActiveParameter != nil {
		out += " @" + info.Parameters[*found.ActiveParameter].Label
	}

	return out
}

const callingSource = `package a

import "strings"

type List[T any] struct{ items []T }

// Push adds v.
func (l *List[T]) Push(v T, times int) bool { return false }

func Map[T, U any](in []T, f func(T) U) []U { return nil }

func join(sep string, parts ...string) string { return strings.Join(parts, sep) }

func use(l *List[int], do func(int) error) {
`

func TestServe_SignatureHelpInUnfinishedCalls(t *testing.T) {
	s := show(t, map[string]string{"a.go": "package a\n"}, nil, nil)

	for _, tc := range []struct {
		line, mark, want string
	}{
		{"l.Push(", "l.Push(|", "Push(v int, times int) bool @v int"},
		{"l.Push(1, ", "1, |", "Push(v int, times int) bool @times int"},
		{"l.Push(len(\"a,b\"), |)", "), |", "Push(v int, times int) bool @times int"},
		{"if l.Push(1, ", "1, |", "Push(v int, times int) bool @times int"},
		{`join(",", "a", "b", `, `"b", |`, "join(sep string, parts ...string) string @parts ...string"},
		{"strings.Repeat(\"é𝄞\", ", "𝄞\", |", "Repeat(s string, count int) string @count int"},
		{"Map([]int{1}, ", "1}, |", "Map(in []T, f func(T) U) []U @f func(T) U"},
		{"Map([]int{", "int{|", ""},
		{"do(", "do(|", "do(int) error @int"},
		{"x := append(l.items, ", "items, |", "append(slice []Type, elems ...Type) []Type @elems ...Type"},
		{"_ = int(", "int(|", ""},
		{"if (", "if (|", ""},
		{"strings.ToUpper", "ToUpper|", "ToUpper(s string) string"},
		{"l.Push((1 + ", "+ |", "Push(v int, times int) bool @v int"},
	} {
		line := strings.ReplaceAll(tc.line, "|", "")
		s.edit("a.go", callingSource+"\t"+line+"\n}\n\nfunc after() {}\n")

		got := s.help("a.go", tc.mark, invoked)
		if got != tc.want {
			t.Errorf("at %q of %q: got %q, want %q", tc.mark, tc.line, got, tc.want)
		}
	}

	s.edit("a.go", callingSource+"\t_ = join(\"x\")\n}\n")

	if got := s.help("a.go", `("x|`, 2); got != "" {
		t.Errorf("typing in a string shows %q", got)
	}

	if got := s.help("a.go", `("x|`, invoked); got == "" {
		t.Error("asking in a string shows nothing")
	}
}

func TestServe_SignatureHelpShowsTheDocComment(t *testing.T) {
	s := show(t, map[string]string{"a.go": callingSource + "\tl.Push()\n}\n"}, map[string]any{"textDocument": map[string]any{
		"signatureHelp": map[string]any{"signatureInformation": map[string]any{"documentationFormat": []string{"markdown"}}},
	}}, nil)

	var found signatureHelp

	s.result("textDocument/signatureHelp", s.at("a.go", "Push(|)"), &found)

	doc := found.Signatures[0].Documentation
	if doc == nil || doc.Kind != "markdown" || !strings.HasPrefix(doc.Value, "Push adds v.") {
		t.Errorf("documentation = %+v", doc)
	}
}

const folded = `// Package a
// folds.
package a

import (
	"os"
	"strings"
)

type T struct {
	name string
}

func f(v int) string {
	switch v {
	case 1:
		return strings.ToUpper(
			os.Args[0],
		)
	}

	return ` + "`" + `
` + "`" + `
}
`

// folds lists each fold as the line it starts on, its kind and what it hides.
func (s *display) folds(name string) []string {
	s.t.Helper()

	var found []foldingRange

	s.result("textDocument/foldingRange", s.document(name), &found)

	out := make([]string, len(found))
	for i, f := range found {
		hidden := s.text(name, span{position{f.StartLine, f.StartCharacter}, position{f.EndLine, f.EndCharacter}})
		out[i] = fmt.Sprintf("%d %s%q", f.StartLine, f.Kind, hidden)
	}

	return out
}

func TestServe_Folds(t *testing.T) {
	s := show(t, map[string]string{"a.go": folded}, nil, nil)

	wants(t, "folds", s.folds("a.go"), []string{
		`0 comment"\n// folds."`,
		`4 imports"\n\t\"os\"\n\t\"strings\"\n"`,
		`9 "\n\tname string\n"`,
		`13 "v int"`,
		`13 "\n\tswitch v {\n\tcase 1:\n\t\treturn strings.ToUpper(\n\t\t\tos.Args[0],\n\t\t)\n\t}\n\n\treturn ` + "`\\n`" + `\n"`,
		`14 "\n\tcase 1:\n\t\treturn strings.ToUpper(\n\t\t\tos.Args[0],\n\t\t)\n\t"`,
		`15 "\n\t\treturn strings.ToUpper(\n\t\t\tos.Args[0],\n\t\t)"`,
		`16 "\n\t\t\tos.Args[0],\n\t\t"`,
		`21 "` + "`\\n`" + `"`,
	})

	lines := show(t, map[string]string{"a.go": folded}, map[string]any{"textDocument": map[string]any{
		"foldingRange": map[string]any{"lineFoldingOnly": true},
	}}, nil)

	if got := lines.folds("a.go"); !slices.Contains(got, `9 "\n\tname string"`) || slices.Contains(got, `13 "v int"`) {
		t.Errorf("with whole lines: %q", got)
	}

	s.edit("a.go", "package a\n\nfunc f() {\n\tg(\n}\n\nfunc g() {\n\tf()\n}\n")

	if got := s.folds("a.go"); !slices.Contains(got, `6 "\n\tf()\n"`) {
		t.Errorf("after an unfinished call: %q", got)
	}
}

func TestServe_SelectionRangesGrowFromThePlace(t *testing.T) {
	s := show(t, map[string]string{"a.go": "package a\n\nfunc f(v []int) int {\n\treturn len(v) + 1\n}\n"}, nil, nil)

	var found []selectionRange

	params := s.document("a.go")
	params["positions"] = []position{s.place("a.go", "len(|v)"), s.place("a.go", "+ |1")}
	s.result("textDocument/selectionRange", params, &found)

	if len(found) != 2 {
		t.Fatalf("%d ranges for 2 positions", len(found))
	}

	var got []string
	for r := &found[0]; r != nil; r = r.Parent {
		got = append(got, s.text("a.go", r.Range))
	}

	if len(got) < 7 || !slices.Equal(got[:4], []string{"v", "len(v)", "len(v) + 1", "return len(v) + 1"}) {
		t.Errorf("ranges = %q", got)
	}

	if s.text("a.go", found[1].Range) != "1" {
		t.Errorf("the second starts at %q", s.text("a.go", found[1].Range))
	}
}

const linked = `package a

import (
	"fmt"

	"golang.org/x/mod/modfile"
	"example.com/secret/key"
)

// See https://go.dev/doc/comment (and golang/go#123).
var _ = fmt.Sprint("é𝄞 http://example.com/x.", modfile.Format, key.Key)
`

func TestServe_LinksImportsAndAddresses(t *testing.T) {
	t.Setenv("GOPRIVATE", "example.com/secret")

	s := show(t, map[string]string{
		"a.go":   linked,
		"go.mod": "module example.com/a\n\ngo 1.27\n\nrequire golang.org/x/mod v0.44.0\n",
	}, nil, nil)

	var found []documentLink

	s.result("textDocument/documentLink", s.document("a.go"), &found)

	var got []string
	for _, l := range found {
		got = append(got, s.text("a.go", l.Range)+" "+l.Target)
	}

	wants(t, "links", got, []string{
		"fmt https://pkg.go.dev/fmt",
		"golang.org/x/mod/modfile https://pkg.go.dev/golang.org/x/mod@v0.44.0/modfile",
		"https://go.dev/doc/comment https://go.dev/doc/comment",
		"golang/go#123 https://github.com/golang/go/issues/123",
		"http://example.com/x http://example.com/x",
	})
}

const hinted = `package a

type Base struct{ ID int }

type T struct {
	Base
	Name string
}

type Color int

const (
	Red Color = iota
	Green
)

func pick[V any](first, second V) (V, error) { return first, nil }

func f(items []T) {
	v, err := pick(1, 2)
	var total = v
	for i, item := range items {
		_, _, _ = i, item, err
	}
	pick(total, total)
	pick(1, 2) // ignore error
	_ = []T{{ID: 1}, {Base{}, "é𝄞"}}
}
`

// hints lists each hint as line:what it follows|label.
func (s *display) hints(name string, from, to int) []string {
	s.t.Helper()

	params := s.document(name)
	params["range"] = span{position{Line: from}, position{Line: to}}

	var found []inlayHint

	s.result("textDocument/inlayHint", params, &found)

	lines := strings.Split(s.texts[name], "\n")

	var out []string

	for _, h := range found {
		before := lines[h.Position.Line]
		at, _ := utf16Encoding.offset([]byte(before), position{Character: h.Position.Character})
		out = append(out, fmt.Sprintf("%d:%s|%s", h.Position.Line, strings.TrimSpace(before[:at]), h.Label))
	}

	return out
}

var allHints = map[string]any{"hints": map[string]bool{
	"assignVariableTypes": true, "compositeLiteralFields": true, "compositeLiteralTypes": true, "constantValues": true,
	"functionTypeParameters": true, "ignoredError": true, "parameterNames": true, "rangeVariableTypes": true,
}}

func TestServe_InlayHintsAreThoseAskedFor(t *testing.T) {
	s := show(t, map[string]string{"a.go": hinted}, nil, nil)

	if got := s.hints("a.go", 0, 40); len(got) != 0 {
		t.Errorf("without settings: %q", got)
	}

	s = show(t, map[string]string{"a.go": hinted}, nil, allHints)

	wants(t, "hints", s.hints("a.go", 0, 40), []string{
		"12:Red Color = iota|= 0", "13:Green|= 1",
		"19:v|int", "19:v, err|error", "19:v, err := pick|[int]", "19:v, err := pick(|first:", "19:v, err := pick(1,|second:",
		"20:var total|int",
		"21:for i|int", "21:for i, item|T",
		"24:pick|[int]", "24:pick(|first:", "24:pick(total,|second:", "24:pick(total, total)| // ignore error",
		"25:pick|[int]", "25:pick(|first:", "25:pick(1,|second:",
		"26:_ = []T{|T", "26:_ = []T{{|Base.", "26:_ = []T{{ID: 1},|T", "26:_ = []T{{ID: 1}, {|Base:", "26:_ = []T{{ID: 1}, {Base{},|Name:",
	})

	wants(t, "hints of a range", s.hints("a.go", 20, 21), []string{"20:var total|int"})

	// Changed settings come without a client to ask for them.
	s.send(t, map[string]any{"method": "workspace/didChangeConfiguration", "params": map[string]any{
		"settings": map[string]any{"gopls": map[string]any{"hints": map[string]bool{"rangeVariableTypes": true}}},
	}})
	wants(t, "after a change of settings", s.hints("a.go", 0, 40), []string{"21:for i|int", "21:for i, item|T"})
}

func TestServe_InlayHintsAreAskedOfTheClient(t *testing.T) {
	root, path := writeModule(t, "package a\n\nfunc f() {\n\tv := 1\n\t_ = v\n}\n")
	c := connect(t)

	r := c.ask(t, "initialize", map[string]any{"rootUri": uriOf(root), "capabilities": map[string]any{
		"workspace": map[string]any{"configuration": true, "inlayHint": map[string]any{"refreshSupport": true}},
	}})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	c.send(t, map[string]any{"method": "initialized", "params": map[string]any{}})

	asked := c.receive(t)
	if asked.Method != "workspace/configuration" {
		t.Fatalf("got %s, want a request for the settings", asked.Method)
	}

	c.send(t, map[string]any{"id": asked.ID, "result": []any{map[string]any{"hints": map[string]bool{"assignVariableTypes": true}}}})

	refresh := c.receive(t)
	if refresh.Method != "workspace/inlayHint/refresh" {
		t.Fatalf("got %s, want a refresh of the hints", refresh.Method)
	}

	c.send(t, map[string]any{"id": refresh.ID, "result": nil})

	r = c.ask(t, "textDocument/inlayHint", map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)}, "range": span{End: position{Line: 9}},
	})

	var found []inlayHint

	err := json.Unmarshal(r.Result, &found)
	if err != nil || len(found) != 1 || found[0].Label != "int" {
		t.Errorf("hints = %s, %v", r.Result, err)
	}
}

const coloured = `package a

import "fmt"

// Print writes [fmt.Println].
func Print[V any](v V) {
	const n = 1
	s := "é𝄞"
	fmt.Printf("%d%% %s", n, s)
	_ = ` + "`" + `raw
line` + "`" + `
	undefined(v)
}
`

var coloursKnown = map[string]any{"textDocument": map[string]any{"semanticTokens": map[string]any{
	"tokenTypes": []string{
		"namespace", "type", "typeParameter", "parameter", "property", "variable", "function", "method",
		"keyword", "comment", "string", "number", "operator", "label",
	},
	"tokenModifiers": []string{"definition", "readonly", "defaultLibrary", "format"},
}}}

// tokens lists each token as line:text kind and modifiers.
func (s *display) tokens(method, name string, params map[string]any) []string {
	s.t.Helper()

	var found semanticTokens

	s.result(method, params, &found)

	lines := strings.Split(s.texts[name], "\n")

	var (
		out  []string
		last position
	)

	for i := 0; i+4 < len(found.Data); i += 5 {
		if found.Data[i] > 0 {
			last.Character = 0
		}

		last.Line += found.Data[i]
		last.Character += found.Data[i+1]
		end := position{last.Line, last.Character + found.Data[i+2]}
		line := []byte(lines[last.Line])
		from, _ := utf16Encoding.offset(line, position{Character: last.Character})
		to, _ := utf16Encoding.offset(line, position{Character: end.Character})

		text := fmt.Sprintf("%d:%s %s", last.Line, line[from:to], []string{
			"namespace", "type", "typeParameter", "parameter", "property", "variable", "function", "method",
			"macro", "keyword", "comment", "string", "number", "operator", "label",
		}[found.Data[i+3]])

		for bit, modifier := range []string{"definition", "readonly", "defaultLibrary", "static", "", "", "", "format"} {
			if found.Data[i+4]&(1<<bit) != 0 {
				text += " " + modifier
			}
		}

		out = append(out, text)
	}

	return out
}

func TestServe_SemanticTokens(t *testing.T) {
	s := show(t, map[string]string{"a.go": coloured}, coloursKnown, nil)

	want := []string{
		"0:package keyword", "0:a namespace",
		"2:import keyword", "2:fmt namespace",
		"4:// Print writes [ comment", "4:fmt namespace", "4:. comment", "4:Println function", "4:]. comment",
		"5:func keyword", "5:Print function definition", "5:V typeParameter definition", "5:any type defaultLibrary",
		"5:v parameter definition", "5:V typeParameter",
		"6:const keyword", "6:n variable definition readonly", "6:1 number",
		"7:s variable definition", "7::= operator", `7:"é𝄞" string`,
		"8:fmt namespace", "8:Printf function", `8:" string`, "8:%d string format", "8:%%  string", "8:%s string format", `8:" string`,
		"8:n variable readonly", "8:s variable",
		"9:_ variable", "9:= operator", "9:`raw string",
		"10:line` string",
		"11:undefined function", "11:v parameter",
	}
	wants(t, "tokens", s.tokens("textDocument/semanticTokens/full", "a.go", s.document("a.go")), want)

	params := s.document("a.go")
	params["range"] = span{position{Line: 7}, position{Line: 8}}
	wants(t, "tokens of a range", s.tokens("textDocument/semanticTokens/range", "a.go", params), []string{
		"7:s variable definition", "7::= operator", `7:"é𝄞" string`,
	})

	s.edit("a.go", "package a\n\nfunc f() {\n\tg(\n}\n\nfunc g() {}\n")

	got := s.tokens("textDocument/semanticTokens/full", "a.go", s.document("a.go"))
	if !slices.Contains(got, "6:g function definition") {
		t.Errorf("after an unfinished call: %q", got)
	}
}

// A change overtakes the request before it, which checking the package is
// still at work on.
func TestServe_AnEditOvertakesARequestForTheTextBefore(t *testing.T) {
	var large strings.Builder

	large.WriteString("package a\n\nimport \"fmt\"\n")

	for i := range 3000 {
		fmt.Fprintf(&large, "\nfunc f%d(n int) string { s := fmt.Sprintf(\"%%d\", n); return s + fmt.Sprint(n) }\n", i)
	}

	s := show(t, map[string]string{"a.go": large.String()}, coloursKnown, allHints)

	change := func(text string) {
		s.version++
		s.send(t, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
			"textDocument":   map[string]any{"uri": s.uri("a.go"), "version": s.version},
			"contentChanges": []map[string]any{{"text": text}},
		}})
	}

	s.edit("a.go", large.String())

	for _, method := range []string{"textDocument/semanticTokens/full", "textDocument/inlayHint", "textDocument/documentHighlight"} {
		change(large.String() + "\nvar _ = 1\n")

		params := s.at("a.go", "|f0(")
		params["range"] = span{End: position{Line: 9000}}

		s.lastID++
		s.send(t, map[string]any{"id": s.lastID, "method": method, "params": params})
		change(large.String())

		r := s.receive(t)
		for r.Method != "" {
			r = s.receive(t)
		}

		if r.Error == nil || r.Error.Code != codeContentModified {
			t.Errorf("%s: %.100s, %+v", method, r.Result, r.Error)
		}
	}
}

// Broken code can have the parser make up names, which must not overlap.
func TestServe_SemanticTokensOfBrokenCodeDoNotOverlap(t *testing.T) {
	s := show(t, map[string]string{"a.go": "package a\n\nfunc f[n(},func"}, coloursKnown, nil)

	var found semanticTokens

	s.result("textDocument/semanticTokens/full", s.document("a.go"), &found)

	// Each token is its line and column from the one before, then its length.
	for i := 5; i+4 < len(found.Data); i += 5 {
		if found.Data[i] == 0 && found.Data[i+1] < found.Data[i-3] {
			t.Errorf("tokens overlap: %v", found.Data)
		}
	}
}

func TestServe_SelectionRangesHoldThePositionAskedAbout(t *testing.T) {
	for name, text := range map[string]string{
		"end of the file":         "package a\n\nfunc f() {}\n\n|",
		"a broken package clause": "packag| a\n\nfunc f() {}\n",
	} {
		t.Run(name, func(t *testing.T) {
			s := show(t, map[string]string{"a.go": strings.Replace(text, "|", "", 1)}, nil, nil)
			at := utf16Encoding.position([]byte(s.texts["a.go"]), strings.Index(text, "|"))

			var found []selectionRange

			params := s.document("a.go")
			params["positions"] = []position{at}
			s.result("textDocument/selectionRange", params, &found)

			for r := &found[0]; r != nil; r = r.Parent {
				before := func(a, b position) bool { return a.Line < b.Line || a.Line == b.Line && a.Character <= b.Character }
				if !before(r.Range.Start, at) || !before(at, r.Range.End) {
					t.Errorf("%+v does not hold %+v", r.Range, at)
				}
			}
		})
	}
}
