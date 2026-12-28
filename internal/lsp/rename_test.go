package lsp

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// renaming starts a client on a module of files that says whether it takes documentChanges.
func renaming(t *testing.T, files map[string]string, documentChanges bool) (*client, string) {
	t.Helper()

	all := map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n"}
	maps.Copy(all, files)

	root := writeFiles(t, all)
	c := connect(t)

	r := c.ask(t, "initialize", map[string]any{
		"rootUri": uriOf(root),
		"capabilities": map[string]any{"workspace": map[string]any{
			"workspaceEdit": map[string]any{"documentChanges": documentChanges},
		}},
	})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	c.send(t, map[string]any{"method": "initialized", "params": map[string]any{}})

	return c, root
}

// cursor is the position after before in text, counted in UTF-16 units.
func cursor(t *testing.T, path, text, before string) map[string]any {
	t.Helper()

	i := strings.Index(text, before)
	if i < 0 {
		t.Fatalf("no %q in %s", before, path)
	}

	p := utf16Encoding.position([]byte(text), i+len(before))

	return at(path, p.Line, p.Character)
}

func renameAt(t *testing.T, c *client, where map[string]any, newName string) reply {
	t.Helper()

	params := maps.Clone(where)
	params["newName"] = newName

	return c.ask(t, "textDocument/rename", params)
}

// renamed applies the edit of r to texts, which are those the server answers
// for, by path below root, and returns the files it changed.
func renamed(t *testing.T, r reply, root string, texts map[string]string) map[string]string {
	t.Helper()

	if r.Error != nil {
		t.Fatal(r.Error.Message)
	}

	var edit workspaceEdit

	err := json.Unmarshal(r.Result, &edit)
	if err != nil {
		t.Fatal(err)
	}

	changes := maps.Clone(edit.Changes)
	for _, d := range edit.DocumentChanges {
		if changes == nil {
			changes = map[string][]textEdit{}
		}

		changes[d.TextDocument.URI] = d.Edits
	}

	out := map[string]string{}

	for uri, edits := range changes {
		path, err := pathOf(uri)
		if err != nil {
			t.Fatal(err)
		}

		name, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}

		out[name] = edited(t, utf16Encoding, texts[name], edits)
	}

	stillCompiles(t, texts, out)

	return out
}

// stillCompiles fails the test when the modules of texts compile, but not with
// the changed files in their place.
func stillCompiles(t *testing.T, texts, changed map[string]string) {
	t.Helper()

	all := map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n"}
	maps.Copy(all, texts)

	if _, ok := texts["go.work"]; ok || hasModule(texts) {
		delete(all, "go.mod")
		maps.Copy(all, texts)
	}

	if compileError(t, all) != "" {
		return
	}

	maps.Copy(all, changed)

	if out := compileError(t, all); out != "" {
		t.Errorf("the renamed code does not compile:\n%s", out)
	}
}

func hasModule(texts map[string]string) bool {
	for name := range texts {
		if filepath.Base(name) == "go.mod" {
			return true
		}
	}

	return false
}

// compileError type-checks every module of files, tests included.
func compileError(t *testing.T, files map[string]string) string {
	t.Helper()

	root := writeFiles(t, files)

	for name := range files {
		if filepath.Base(name) != "go.mod" {
			continue
		}

		for _, goos := range []string{runtime.GOOS, "windows"} {
			cmd := exec.CommandContext(t.Context(), "go", "vet", "./...")
			cmd.Dir = filepath.Join(root, filepath.Dir(name))

			cmd.Env = append(os.Environ(), "GOPROXY=off", "GOOS="+goos)

			out, err := cmd.CombinedOutput()
			if err != nil {
				return name + " " + goos + ": " + string(out)
			}
		}
	}

	return ""
}

func wantTexts(t *testing.T, got, want map[string]string) {
	t.Helper()

	for _, name := range slices.Sorted(maps.Keys(want)) {
		if got[name] != want[name] {
			t.Errorf("%s:\n%q\nwant\n%q", name, got[name], want[name])
		}
	}

	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("%s changed to %q", name, got[name])
		}
	}
}

// replaced is each of texts with old replaced by new.
func replaced(texts map[string]string, old, with string, names ...string) map[string]string {
	out := map[string]string{}
	for _, name := range names {
		out[name] = strings.ReplaceAll(texts[name], old, with)
	}

	return out
}

func TestServe_RenameReadsTheUnsavedTextOfEveryFile(t *testing.T) {
	texts := map[string]string{
		"a.go": "package a\n\nfunc Old() {}\n",
		"b.go": "package a\n\nfunc b() { Old() }\n",
	}
	c, root := renaming(t, texts, false)
	a, b := filepath.Join(root, "a.go"), filepath.Join(root, "b.go")

	// Both move what is on disk, and b.go gains a use.
	texts["a.go"] = "package a\n\n// moved\n\nfunc Old() {}\n"
	texts["b.go"] = "package a\n\nvar x = 1\n\nfunc b() { Old(); Old() }\n"
	open(t, c, a, texts["a.go"])
	open(t, c, b, texts["b.go"])

	got := renamed(t, renameAt(t, c, cursor(t, a, texts["a.go"], "func "), "New"), root, texts)
	want := replaced(texts, "Old", "New", "a.go", "b.go")
	wantTexts(t, got, want)

	// The second rename is planned from the text as it is by then.
	texts["b.go"] = "package a\n\nfunc b() {\n\tOld()\n}\n"
	c.send(t, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
		"textDocument":   map[string]any{"uri": uriOf(b), "version": 2},
		"contentChanges": []map[string]any{{"text": texts["b.go"]}},
	}})

	got = renamed(t, renameAt(t, c, cursor(t, a, texts["a.go"], "func "), "New"), root, texts)
	wantTexts(t, got, replaced(texts, "Old", "New", "a.go", "b.go"))

	// And from a file that appeared on disk.
	texts["c.go"] = "package a\n\nfunc c() { Old() }\n"

	err := os.WriteFile(filepath.Join(root, "c.go"), []byte(texts["c.go"]), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	c.send(t, map[string]any{"method": "workspace/didChangeWatchedFiles", "params": map[string]any{
		"changes": []map[string]any{{"uri": uriOf(filepath.Join(root, "c.go")), "type": 1}},
	}})

	got = renamed(t, renameAt(t, c, cursor(t, a, texts["a.go"], "func "), "New"), root, texts)
	wantTexts(t, got, replaced(texts, "Old", "New", "a.go", "b.go", "c.go"))

	// A file that is not saved yet, and one that is what is on disk again.
	d := filepath.Join(root, "d.go")
	texts["d.go"] = "package a\n\nvar _ = Old\n"
	open(t, c, d, texts["d.go"])
	c.send(t, map[string]any{"method": "textDocument/didClose", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(b)},
	}})

	texts["b.go"] = "package a\n\nfunc b() { Old() }\n"
	got = renamed(t, renameAt(t, c, cursor(t, a, texts["a.go"], "func "), "New"), root, texts)
	wantTexts(t, got, replaced(texts, "Old", "New", "a.go", "b.go", "c.go", "d.go"))
}

func TestServe_RenameGivesVersionedDocumentChangesToAClientThatTakesThem(t *testing.T) {
	texts := map[string]string{"a.go": "package a\n\nfunc Old() {}\n", "b.go": "package a\n\nfunc b() { Old() }\n"}
	c, root := renaming(t, texts, true)
	a := filepath.Join(root, "a.go")
	open(t, c, a, texts["a.go"])

	r := renameAt(t, c, cursor(t, a, texts["a.go"], "func "), "New")

	var edit workspaceEdit

	err := json.Unmarshal(r.Result, &edit)
	if err != nil || len(edit.Changes) != 0 || len(edit.DocumentChanges) != 2 {
		t.Fatalf("%s %v %v", r.Result, err, r.Error)
	}

	open1, closed := edit.DocumentChanges[0].TextDocument.Version, edit.DocumentChanges[1].TextDocument.Version
	if open1 == nil || *open1 != 1 || closed != nil {
		t.Errorf("versions = %v %v, want 1 and null", open1, closed)
	}
}

func TestServe_RenamesEveryKindOfName(t *testing.T) {
	texts := map[string]string{
		"a.go": `package a

import (
	"fmt"

	"example.com/a/sub"
)

type Shape interface{ Area() int }

type Square struct{ Side int }

func (s Square) Area() int { return s.Side * s.Side }

type Holder[T any] struct{ Square; value T }

func use() {
	h := Holder[int]{Square: Square{Side: 1}}
	var s Shape = h.Square
	for i := range 3 {
		fmt.Println(s.Area(), h.Square.Side, h.value, sub.Limit, i)
	}
}
`,
		"a_test.go":    "package a\n\nimport \"testing\"\n\nfunc TestUse(t *testing.T) { _ = Square{Side: 2}.Area() }\n",
		"ext_test.go":  "package a_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/a\"\n)\n\nfunc TestExt(t *testing.T) { _ = a.Square{Side: 2}.Area() }\n",
		"sub/sub.go":   "// Package sub holds a limit.\npackage sub\n\nconst Limit = 1\n",
		"other/use.go": "package other\n\nimport \"example.com/a/sub\"\n\nvar _ = sub.Limit\n",
	}
	all := []string{"a.go", "a_test.go", "ext_test.go"}

	for _, tc := range []struct {
		name, file, before, newName string
		want                        func() map[string]string
	}{
		{"type, and the fields it names", "a.go", "int }\n\ntype ", "Box", func() map[string]string {
			return replaced(texts, "Square", "Box", all...)
		}},
		{"type, at an embedded field", "a.go", "h.", "Box", func() map[string]string {
			return replaced(texts, "Square", "Box", all...)
		}},
		{"field", "a.go", "s.Side * s.", "Edge", func() map[string]string {
			return replaced(texts, "Side", "Edge", all...)
		}},
		{"method and the interface it satisfies", "a.go", "s.Area", "Size", func() map[string]string {
			return replaced(texts, "Area", "Size", all...)
		}},
		{"interface method", "a.go", "interface{ ", "Size", func() map[string]string {
			return replaced(texts, "Area", "Size", all...)
		}},
		{"local", "a.go", "s.Area(), h.Square.Side, h.value, sub.Limit, ", "n", func() map[string]string {
			out := replaced(texts, "for i ", "for n ", "a.go")
			out["a.go"] = strings.ReplaceAll(out["a.go"], "Limit, i)", "Limit, n)")

			return out
		}},
		{"type parameter", "a.go", "Holder[", "E", func() map[string]string {
			out := replaced(texts, "[T any]", "[E any]", "a.go")
			out["a.go"] = strings.ReplaceAll(out["a.go"], "value T", "value E")

			return out
		}},
		{"constant of another package, at a use", "a.go", "sub.Lim", "Max", func() map[string]string {
			out := replaced(texts, "sub.Limit", "sub.Max", "a.go", "other/use.go")
			out["sub/sub.go"] = strings.ReplaceAll(texts["sub/sub.go"], "const Limit", "const Max")

			return out
		}},
		{"import that leaves the name to the package", "a.go", "\tfm", "f", func() map[string]string {
			out := replaced(texts, "fmt.Println", "f.Println", "a.go")
			out["a.go"] = strings.ReplaceAll(out["a.go"], "\t\"fmt\"", "\tf \"fmt\"")

			return out
		}},
		{"package", "sub/sub.go", "\npackage ", "bound", func() map[string]string {
			out := replaced(texts, "sub.Limit", "bound.Limit", "a.go", "other/use.go")
			out["sub/sub.go"] = strings.ReplaceAll(texts["sub/sub.go"], "package sub", "package bound")

			return out
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, root := renaming(t, texts, false)
			path := filepath.Join(root, tc.file)

			got := renamed(t, renameAt(t, c, cursor(t, path, texts[tc.file], tc.before), tc.newName), root, texts)
			wantTexts(t, got, tc.want())
		})
	}
}

func TestServe_RenameCountsUTF16UnitsAndRenamesWhereOnlyAnotherBuildLooks(t *testing.T) {
	texts := map[string]string{
		"a.go":         "package a\n\nconst Old = 1\n\nvar _, _ = \"😀é\", Old\n",
		"a_windows.go": "package a\n\nvar _ = Old\n",
	}
	c, root := renaming(t, texts, false)
	a := filepath.Join(root, "a.go")

	got := renamed(t, renameAt(t, c, cursor(t, a, texts["a.go"], "\"😀é\", "), "New"), root, texts)
	wantTexts(t, got, replaced(texts, "Old", "New", "a.go", "a_windows.go"))

	got = renamed(t, renameAt(t, c, cursor(t, filepath.Join(root, "a_windows.go"), texts["a_windows.go"], "_ = "), "New"), root, texts)
	wantTexts(t, got, replaced(texts, "Old", "New", "a.go", "a_windows.go"))
}

func TestServe_RenameInANestedModule(t *testing.T) {
	texts := map[string]string{
		"a.go":     "package a\n\nfunc Outer() {}\n",
		"n/go.mod": "module example.com/n\n\ngo 1.24\n\nrequire example.com/a v0.0.0\n\nreplace example.com/a => ../\n",
		"n/n.go":   "package n\n\nimport \"example.com/a\"\n\nfunc Inner() { a.Outer() }\n",
		"n/m/m.go": "package m\n\nimport \"example.com/n\"\n\nfunc use() { n.Inner() }\n",
	}
	c, root := renaming(t, texts, false)

	got := renamed(t, renameAt(t, c, cursor(t, filepath.Join(root, "n/n.go"), texts["n/n.go"], "func "), "Deep"), root, texts)
	wantTexts(t, got, replaced(texts, "Inner", "Deep", "n/n.go", "n/m/m.go"))

	got = renamed(t, renameAt(t, c, cursor(t, filepath.Join(root, "a.go"), texts["a.go"], "func "), "Far"), root, texts)
	wantTexts(t, got, replaced(texts, "Outer", "Far", "a.go", "n/n.go"))
}

func refusal(t *testing.T, r reply, contains string) {
	t.Helper()

	if r.Error == nil {
		t.Fatalf("answered %s, want a refusal", r.Result)
	}

	first, _, _ := strings.Cut(r.Error.Message, "\n")
	if !strings.Contains(first, contains) {
		t.Errorf("refusal = %q, want it to say %q", r.Error.Message, contains)
	}
}

func TestServe_PrepareRename(t *testing.T) {
	texts := map[string]string{
		"a.go":   "// Package a is.\npackage a\n\nimport \"strings\"\n\nfunc init() {}\n\nfunc use(n int) string { return strings.Repeat(\"x\", len(\"é\")+n) }\n",
		"gen.go": "// Code generated by hand. DO NOT EDIT.\n\npackage a\n\nfunc Made() {}\n\nvar _ = use\n",
		"b.go":   "package a\n\nfunc b() { Made() }\n",
	}
	c, root := renaming(t, texts, false)
	a := filepath.Join(root, "a.go")

	r := c.ask(t, "textDocument/prepareRename", cursor(t, a, texts["a.go"], "func us"))

	var got struct {
		Range       span   `json:"range"`
		Placeholder string `json:"placeholder"`
	}

	err := json.Unmarshal(r.Result, &got)
	if err != nil || got.Placeholder != "use" || got.Range != (span{position{7, 5}, position{7, 8}}) {
		t.Fatalf("%s %v %v", r.Result, r.Error, err)
	}

	for _, tc := range []struct{ file, before, want string }{
		{"a.go", "ret", "no name"},
		{"a.go", "n int) str", "builtin"},
		{"a.go", "strings.Rep", "outside the workspace"},
		{"a.go", "func in", "init"},
		{"gen.go", "func Ma", "generated"},
		{"b.go", "Ma", "generated"},
	} {
		path := filepath.Join(root, tc.file)
		where := cursor(t, path, texts[tc.file], tc.before)

		t.Run(tc.file+" "+tc.before, func(t *testing.T) {
			refusal(t, c.ask(t, "textDocument/prepareRename", where), tc.want)
			refusal(t, renameAt(t, c, where, "other"), tc.want)
		})
	}
}

func TestServe_RenameRefuses(t *testing.T) {
	texts := map[string]string{
		"a.go":       "package a\n\ntype T struct{}\n\nfunc (T) String() string { return \"\" }\n\nfunc Used() {}\n\nfunc Other() {}\n",
		"sub/sub.go": "package sub\n\nimport \"example.com/a\"\n\nvar _ = a.Used\n",
		"i/i.go":     "package i\n\ntype I interface{ M() }\n\nfunc Use(x I) {}\n",
		"impl/i.go":  "package impl\n\nimport \"example.com/a/i\"\n\ntype T struct{}\n\nfunc (T) M() {}\n\nfunc use() { i.Use(T{}) }\n",
	}
	c, root := renaming(t, texts, false)
	a := filepath.Join(root, "a.go")

	for _, tc := range []struct{ before, newName, want string }{
		{"func Us", "func", "identifier"},
		{"func Us", "_", "identifier"},
		{"func Us", "Used", "already"},
		{"func Us", "Other", "already exists"},
		{"func Us", "used", "another package"},
		{"func (T) Str", "Text", "fmt.Stringer"},
	} {
		t.Run(tc.before+" "+tc.newName, func(t *testing.T) {
			refusal(t, renameAt(t, c, cursor(t, a, texts["a.go"], tc.before), tc.newName), tc.want)
		})
	}

	// Only the implementation, which nothing calls, is in another package.
	refusal(t, renameAt(t, c, cursor(t, filepath.Join(root, "i/i.go"), texts["i/i.go"], "interface{ "), "m"), "another package")
}

func TestServe_RenameRefusesANameThatClashes(t *testing.T) {
	texts := map[string]string{
		"a.go": "package a\n\nimport \"log\"\n\ntype printer interface{ Print(...any) }\n\nvar _ printer = log.Default()\n\n" +
			"type Inner struct{}\n\ntype Outer struct {\n\tInner\n\tName string\n}\n\n" +
			"func helper() int { return len(\"\") }\n\nfunc (Inner) Hello() {}\n\nvar _ = helper\n",
		"sub/sub.go": "package sub\n",
	}
	c, root := renaming(t, texts, true)

	for _, tc := range []struct{ file, before, newName, want string }{
		{"a.go", "func help", "len", "would refer to the renamed helper"},
		{"a.go", "func help", "log", "already declared by an import"},
		{"a.go", "type Inn", "Name", "already has a field or method named Name"},
		{"a.go", "(Inner) Hel", "Name", "already has a field or method named Name"},
		{"a.go", "interface{ Pri", "Write", "*log.Logger"},
		{"sub/sub.go", "package su", "init", "init"},
	} {
		t.Run(tc.before+" "+tc.newName, func(t *testing.T) {
			where := cursor(t, filepath.Join(root, tc.file), texts[tc.file], tc.before)
			refusal(t, renameAt(t, c, where, tc.newName), tc.want)
		})
	}
}

func TestServe_RenameWithASyntaxErrorElsewhere(t *testing.T) {
	texts := map[string]string{
		"a.go":           "package a\n\nfunc Old() {}\n\nfunc Kept() {}\n",
		"broken/b.go":    "package broken\n\nfunc unrelated( {\n",
		"mention/m.go":   "package mention\n\nimport \"example.com/a\"\n\nfunc f( { a.Kept() }\n",
		"elsewhere/e.go": "package elsewhere\n\nfunc g( { Old() }\n",
	}
	c, root := renaming(t, texts, false)
	a := filepath.Join(root, "a.go")

	got := renamed(t, renameAt(t, c, cursor(t, a, texts["a.go"], "func "), "New"), root, texts)
	wantTexts(t, got, replaced(texts, "Old", "New", "a.go"))

	refusal(t, renameAt(t, c, cursor(t, a, texts["a.go"], "{}\n\nfunc "), "Held"), "mention/m.go has a syntax error")
}

func TestServe_RenameIsContentModifiedWhenADocumentChangesMeanwhile(t *testing.T) {
	// The import keeps the plan busy until the server has read the change.
	texts := map[string]string{"a.go": "package a\n\nfunc Old() {}\n", "b.go": "package a\n\nimport _ \"net/http\"\n"}
	c, root := renaming(t, texts, false)
	a := filepath.Join(root, "a.go")
	open(t, c, a, texts["a.go"])

	params := cursor(t, a, texts["a.go"], "func ")
	params["newName"] = "New"
	c.send(t, map[string]any{"id": 99, "method": "textDocument/rename", "params": params})
	c.send(t, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
		"textDocument":   map[string]any{"uri": uriOf(a), "version": 2},
		"contentChanges": []map[string]any{{"text": "package a\n\n\nfunc Old() {}\n"}},
	}})

	r := c.receive(t)
	if r.ID != 99 || r.Error == nil || r.Error.Code != codeContentModified {
		t.Fatalf("reply %d %s %+v, want content modified", r.ID, r.Result, r.Error)
	}
}

func TestServe_RenameRefusesWhatItWouldLeaveOut(t *testing.T) {
	texts := map[string]string{
		"a.go":      "package a\n\nfunc Old() {}\n\n",
		"a_test.go": "package a\n\nfunc broken() { Old(); undefined() }\n",
	}
	c, root := renaming(t, texts, false)
	a := filepath.Join(root, "a.go")

	refusal(t, renameAt(t, c, cursor(t, a, texts["a.go"], "func "), "New"), "a_test.go:3")
}

func TestServe_RenameReportsLoadingTheStrictWorkspace(t *testing.T) {
	root, path := writeModule(t, "package a\n\nfunc Old() {}\n")
	c := connect(t)
	c.initialize(t, map[string]any{
		"rootUri":      uriOf(root),
		"capabilities": map[string]any{"window": map[string]any{"workDoneProgress": true}},
	})

	// progress answers the server's request for a token, and reads to its end.
	progress := func() {
		create := c.asked(t, "window/workDoneProgress/create")
		c.send(t, map[string]any{"id": create.ID, "result": nil})
		c.asked(t, "$/progress")
		c.asked(t, "$/progress")
	}
	progress() // of the first load

	params := at(path, 2, 5)
	params["newName"] = "New"
	c.send(t, map[string]any{"id": 9, "method": "textDocument/rename", "params": params})

	// The reply does not wait for the progress, which a quick load lets it pass.
	var seen []string

	for range 4 {
		r := c.receive(t)

		switch {
		case r.Method == "window/workDoneProgress/create":
			c.send(t, map[string]any{"id": r.ID, "result": nil})
		case r.Method == "" && (r.ID != 9 || r.Error != nil):
			t.Fatalf("reply %d %+v", r.ID, r.Error)
		}

		seen = append(seen, r.Method)
	}

	slices.Sort(seen)

	want := []string{"", "$/progress", "$/progress", "window/workDoneProgress/create"}
	if !slices.Equal(seen, want) {
		t.Fatalf("got %q, want %q", seen, want)
	}
}

// A program beside the code, which no build includes.
func TestServe_RenameAndFilesThatNoBuildIncludes(t *testing.T) {
	const program = "//go:build ignore\n\npackage main\n\n"

	decls := "package a\n\nfunc Gen() {}\n\ntype T struct{ Field int }\n\nfunc (T) Method() {}\n\ntype conf struct{ name string }\n\nvar _ = conf{}.name\n"

	for _, tc := range []struct{ name, file, code, before, refused string }{
		{"a function", "gen/main.go", program + "import \"example.com/a\"\n\nfunc main() { a.Gen() }\n", "func Ge", "gen/main.go:7"},
		{"a method", "gen/main.go", program + "import \"example.com/a\"\n\nfunc main() { a.T{}.Method() }\n", "(T) Meth", "gen/main.go:7"},
		{"a field", "gen/main.go", program + "import \"example.com/a\"\n\nfunc main() { _ = a.T{}.Field }\n", "struct{ Fie", "gen/main.go:7"},
		{
			"through another package", "gen/main.go",
			program + "import \"example.com/a/b\"\n\nfunc main() { b.New().Method() }\n", "(T) Meth", "gen/main.go:7",
		},
		{
			"beside the code", "gen.go",
			program + "import \"example.com/a\"\n\nfunc main() { a.Gen() }\n", "func Ge", "gen.go:7",
		},
		{"a name of its own", "gen.go", program + "func main() { name := \"\"; _ = name }\n", "struct{ na", ""},
		{"a name of its own that is exported", "gen/main.go", program + "func Gen() {}\n\nfunc main() { Gen() }\n", "func Ge", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			texts := map[string]string{
				"a.go": decls, "b/b.go": "package b\n\nimport \"example.com/a\"\n\nfunc New() a.T { return a.T{} }\n", tc.file: tc.code,
			}
			c, root := renaming(t, texts, false)
			a := filepath.Join(root, "a.go")

			r := renameAt(t, c, cursor(t, a, decls, tc.before), "Other")
			if tc.refused != "" {
				refusal(t, r, tc.refused)
				return
			}

			renamed(t, r, root, texts)
		})
	}
}

func TestServe_RenameUnexportsWhatAnExternalTestPackageDeclares(t *testing.T) {
	texts := map[string]string{
		"a.go":       "package a\n",
		"p_test.go":  "package a_test\n\nfunc Helper() {}\n\nvar _ = Helper\n",
		"p2_test.go": "package a_test\n\nfunc use() { Helper() }\n",
	}
	c, root := renaming(t, texts, false)
	path := filepath.Join(root, "p_test.go")

	got := renamed(t, renameAt(t, c, cursor(t, path, texts["p_test.go"], "func Help"), "helper"), root, texts)
	wantTexts(t, got, replaced(texts, "Helper", "helper", "p_test.go", "p2_test.go"))
}

// The state of a test before the code it asks for is written.
func TestServe_RenameALocalInATestFileThatDoesNotTypeCheck(t *testing.T) {
	texts := map[string]string{
		"a.go":      "package a\n",
		"a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestZ(t *testing.T) {\n\tloc := 1\n\t_ = loc\n\tundefined(loc)\n}\n",
	}
	c, root := renaming(t, texts, false)
	path := filepath.Join(root, "a_test.go")

	got := renamed(t, renameAt(t, c, cursor(t, path, texts["a_test.go"], "\tlo"), "value"), root, texts)
	wantTexts(t, got, replaced(texts, "loc", "value", "a_test.go"))
}

func TestServe_RenameRefusesAnInterfaceDeclaredInAFunction(t *testing.T) {
	texts := map[string]string{"a.go": "package a\n\ntype T struct{}\n\nfunc (T) Is() bool { return true }\n\n" +
		"func f() {\n\ttype is interface{ Is() bool }\n\tvar v is = T{}\n\t_ = v.Is()\n}\n"}
	c, root := renaming(t, texts, false)
	a := filepath.Join(root, "a.go")

	where := cursor(t, a, texts["a.go"], "interface{ I")
	refusal(t, c.ask(t, "textDocument/prepareRename", where), "interface declared inside a function")
	refusal(t, renameAt(t, c, where, "Has"), "interface declared inside a function")
	refusal(t, renameAt(t, c, cursor(t, a, texts["a.go"], "(T) I"), "Has"), "the interface declared inside a function at a.go:8")
}

// A client that says it watches the files, and does not tell of this change.
func TestServe_RenameTakesInADiskChangeItWasNotToldOf(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(path string) error
	}{
		{"changed", func(path string) error {
			return os.WriteFile(path, []byte("package a\n\n// Moved.\n\nfunc b() { Old(); Old() }\n"), 0o600)
		}},
		{"deleted", os.Remove},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeFiles(t, map[string]string{
				"go.mod": goModFile, "a.go": "package a\n\nfunc Old() {}\n", "b.go": "package a\n\nfunc b() { Old() }\n",
			})
			c, _ := watchingClient(t, root, map[string]any{})
			a, b := filepath.Join(root, "a.go"), filepath.Join(root, "b.go")

			rename := func() reply { return renameAt(t, c, at(a, 2, 5), "New") }
			if r := rename(); r.Error != nil {
				t.Fatal(r.Error.Message)
			}

			err := tc.change(b)
			if err != nil {
				t.Fatal(err)
			}

			r := rename()
			if r.Error == nil || r.Error.Code != codeContentModified {
				t.Fatalf("reply %s %+v, want content modified", r.Result, r.Error)
			}

			if r := rename(); r.Error != nil {
				t.Fatal(r.Error.Message)
			}
		})
	}
}

// An editor may show the first line of a refusal only.
func TestServe_RenameRefusalsSayWhereAndWhyOnTheirFirstLine(t *testing.T) {
	texts := map[string]string{
		"a.go":            "package a\n\ntype T struct{ Field int }\n\nfunc (T) Method() {}\n\nfunc f() {\n\ttype loc struct{}\n\tvar o struct{ loc }\n\t_ = o.loc\n}\n",
		"b/b.go":          "package b\n\nimport \"example.com/a\"\n\nvar _ = a.T{}.Field\n",
		"c_test.go":       "package a\n\nfunc g() { T{}.Method(); undefined().Method() }\n",
		"_x/data_test.go": "package x\n\nvar Loose int\n",
	}
	c, root := renaming(t, texts, false)

	for _, tc := range []struct{ file, before, newName, want string }{
		{"a.go", "struct{ Fie", "field", "b/b.go:5"},
		{"a.go", "(T) Meth", "Other", "c_test.go:3"},
		{"a.go", "_ = o.lo", "other", "loc is embedded at a.go:9"},
		{"_x/data_test.go", "var Loo", "Tight", "no package includes"},
	} {
		t.Run(tc.before, func(t *testing.T) {
			r := renameAt(t, c, cursor(t, filepath.Join(root, tc.file), texts[tc.file], tc.before), tc.newName)
			refusal(t, r, tc.want)

			if r.Error != nil && r.Error.Code != codeRequestFailed {
				t.Errorf("code %d", r.Error.Code)
			}
		})
	}
}

// Code that gofmt has not seen may write an import with no space before its path.
func TestServe_RenameNamesAnImportThatHasNoSpaceBeforeItsPath(t *testing.T) {
	texts := map[string]string{
		"a.go":       "package a\n\nimport\"example.com/a/sub\"\n\nvar _ = sub.X\n",
		"sub/sub.go": "package sub\n\nvar X int\n",
	}
	c, root := renaming(t, texts, false)
	a := filepath.Join(root, "a.go")

	got := renamed(t, renameAt(t, c, cursor(t, a, texts["a.go"], "import\"exa"), "other"), root, texts)
	wantTexts(t, got, map[string]string{"a.go": "package a\n\nimport other \"example.com/a/sub\"\n\nvar _ = other.X\n"})
}

func TestServe_RenameChangesUsesInGeneratedFilesAndSaysWhich(t *testing.T) {
	texts := map[string]string{
		"a.go":     "package a\n\ntype T struct{ Field int }\n\nfunc (T) Method() {}\n\nfunc Func() {}\n",
		"gen.go":   "// Code generated by hand. DO NOT EDIT.\n\npackage a\n\nfunc Made() { Func(); T{}.Method(); _ = T{}.Field }\n",
		"p/p.go":   "package p\n",
		"p/gen.go": "// Code generated by hand. DO NOT EDIT.\n\npackage p\n",
		"b/gen.go": "// Code generated by hand. DO NOT EDIT.\n\npackage b\n\nimport \"example.com/a\"\n\nvar _ = a.Func\n",
	}
	c, root := renaming(t, texts, false)

	for _, tc := range []struct {
		file, before string
		generated    []string
	}{
		{"a.go", "func Fu", []string{"b/gen.go", "gen.go"}},
		{"a.go", "(T) Meth", []string{"gen.go"}},
		{"a.go", "struct{ Fie", []string{"gen.go"}},
		{"p/p.go", "package ", []string{"p/gen.go"}},
	} {
		t.Run(tc.before, func(t *testing.T) {
			path := filepath.Join(root, tc.file)

			params := cursor(t, path, texts[tc.file], tc.before)
			params["newName"] = "Other"
			c.send(t, map[string]any{"id": 77, "method": "textDocument/rename", "params": params})

			var shown struct {
				Type    int    `json:"type"`
				Message string `json:"message"`
			}

			err := json.Unmarshal(c.asked(t, "window/showMessage").Params, &shown)
			if err != nil {
				t.Fatal(err)
			}

			_, listed, _ := strings.Cut(shown.Message, ": ")
			if shown.Type != 2 || listed != strings.Join(tc.generated, ", ") {
				t.Errorf("message %d %q, want %v", shown.Type, shown.Message, tc.generated)
			}

			renamed(t, c.receive(t), root, texts)
		})
	}
}

// A watcher may tell of a write that the server has read already.
func TestServe_RenameIsNotOvertakenByAnEventForAFileThatReadsAsBefore(t *testing.T) {
	// The import keeps the plan busy until the server has read the event.
	texts := map[string]string{"a.go": "package a\n\nfunc Old() {}\n", "b.go": "package a\n\nimport _ \"net/http\"\n"}
	c, root := renaming(t, texts, false)
	a := filepath.Join(root, "a.go")
	open(t, c, a, texts["a.go"])

	// The modules are loaded, and hold b.go.
	result[json.RawMessage](t, c.ask(t, "textDocument/definition", cursor(t, a, texts["a.go"], "func ")))

	params := cursor(t, a, texts["a.go"], "func ")
	params["newName"] = "New"
	c.send(t, map[string]any{"id": 99, "method": "textDocument/rename", "params": params})
	c.send(t, map[string]any{"method": "workspace/didChangeWatchedFiles", "params": map[string]any{
		"changes": []map[string]any{{"uri": uriOf(filepath.Join(root, "b.go")), "type": 2}},
	}})

	wantTexts(t, renamed(t, c.receive(t), root, texts), replaced(texts, "Old", "New", "a.go"))
}
