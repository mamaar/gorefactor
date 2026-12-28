package lsp

import (
	"go/format"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// actionsAt asks for the actions at the first occurrence of before in text, or
// at the start of the file.
func actionsAt(t *testing.T, c *client, path, text, before string, only ...string) reply {
	t.Helper()

	var p position

	if before != "" {
		i := strings.Index(text, before)
		if i < 0 {
			t.Fatalf("no %q in %s", before, path)
		}

		p = utf16Encoding.position([]byte(text), i)
	}

	return c.ask(t, "textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
		"range":        span{Start: p, End: p},
		"context":      map[string]any{"diagnostics": []any{}, "only": only},
	})
}

// titled returns the titles of actions.
func titled(actions []codeAction) []string {
	out := make([]string, len(actions))
	for i, a := range actions {
		out[i] = a.Title
	}

	return out
}

// applied is text, that of path, with the edits of a, which must be all of its
// edits and leave a file that gofmt takes.
func applied(t *testing.T, a codeAction, path, text string) string {
	t.Helper()

	edits := a.Edit.Changes[uriOf(path)]
	others := len(a.Edit.Changes) - 1

	for _, d := range a.Edit.DocumentChanges {
		if d.TextDocument.URI == uriOf(path) {
			edits = d.Edits
		}

		others = len(a.Edit.DocumentChanges) - 1
	}

	if len(edits) == 0 || others != 0 {
		t.Fatalf("%s: edits %+v", a.Title, a.Edit)
	}

	out := edited(t, utf16Encoding, text, edits)

	_, err := format.Source([]byte(out))
	if err != nil {
		t.Errorf("%s: %v\n%s", a.Title, err, out)
	}

	return out
}

const fixable = `package a

import (
	"fmt"
	"net/url"
)

var Failure = url.Error{"a", "b", nil}

const Name = "a" + "b"

func Differ[T comparable](x, y T) bool { return !(x != y) }

func Early(n int) {
	if n > 0 {
		n++
		n++
		n++
		println(n)
	}
}

// Dead has an emoji 😀 before what is unreachable.
func Dead() {
	_ = "😀"; return
	fmt.Println()
}
`

// The text each fix of fixable leaves behind, as what it replaces in it.
var fixesOfFixable = map[string]struct{ before, old, new string }{
	"composites":       {"url.Error{", `url.Error{"a", "b", nil}`, `url.Error{Op: "a", URL: "b", Err: nil}`},
	"adjacentliterals": {`"a" + "b"`, `"a" + "b"`, `"ab"`},
	"boolsimplify":     {"!(x != y)", "!(x != y)", "x == y"},
	"earlyreturn": {
		"if n > 0",
		"\tif n > 0 {\n\t\tn++\n\t\tn++\n\t\tn++\n\t\tprintln(n)\n\t}\n",
		"\tif n <= 0 {\n\t\treturn\n\t}\n\n\tn++\n\tn++\n\tn++\n\tprintln(n)\n",
	},
}

func TestServe_QuickFixesVetAndOwnFindingsOfUnsavedText(t *testing.T) {
	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a_test.go": "package a\n"})
	path := filepath.Join(root, "a_test.go")
	c := connect(t)
	c.start(t, root)
	c.didOpen(t, path, fixable)

	for analyzer, fix := range fixesOfFixable {
		got := result[[]codeAction](t, actionsAt(t, c, path, fixable, fix.before, quickFix))
		if len(got) != 1 || got[0].Kind != quickFix || len(got[0].Diagnostics) != 1 || got[0].Diagnostics[0].Source != analyzer {
			t.Errorf("%s: got %+v", analyzer, got)
			continue
		}

		if after, want := applied(t, got[0], path, fixable), strings.Replace(fixable, fix.old, fix.new, 1); after != want {
			t.Errorf("%s: got %s\nwant %s", analyzer, after, want)
		}
	}

	// The fix makes the import unused, so it goes too.
	got := result[[]codeAction](t, actionsAt(t, c, path, fixable, "fmt.Println", quickFix))
	if len(got) != 1 {
		t.Fatalf("unreachable: %v", titled(got))
	}

	after := applied(t, got[0], path, fixable)
	if strings.Contains(after, "fmt") || !strings.Contains(after, `_ = "😀"`) {
		t.Errorf("unreachable: got %s", after)
	}

	if got := result[[]codeAction](t, actionsAt(t, c, path, fixable, "const", quickFix)); len(got) != 0 {
		t.Errorf("nothing is wrong there, got %v", titled(got))
	}
}

func TestServe_FixAllLeavesOutWhatDeletesCodeOrChangesWhatItDoes(t *testing.T) {
	const text = fixable + `
func Self(n int) { n = n }

func Wrap(err error) error { return fmt.Errorf("Failed: %v.", err) }
`

	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": text})
	path := filepath.Join(root, "a.go")
	c := connect(t)
	c.start(t, root)

	got := result[[]codeAction](t, actionsAt(t, c, path, text, "", sourceFixAll))
	if len(got) != 1 || got[0].Kind != sourceFixAll {
		t.Fatalf("got %+v", got)
	}

	want := text
	for _, fix := range fixesOfFixable {
		want = strings.Replace(want, fix.old, fix.new, 1)
	}

	if after := applied(t, got[0], path, text); after != want {
		t.Errorf("got %s\nwant %s", after, want)
	}

	for before, title := range map[string]string{"n = n": "Remove self-assignment", `"Failed: %v."`: "Replace %v with %w"} {
		quick := result[[]codeAction](t, actionsAt(t, c, path, text, before, "quickfix"))
		if !slices.ContainsFunc(titled(quick), func(s string) bool { return strings.Contains(s, title) }) {
			t.Errorf("%s: offered one by one %v", before, titled(quick))
		}
	}
}

func TestServe_FixAllMakesOneOfOverlappingFixes(t *testing.T) {
	const text = "package a\n\nfunc F(s string) bool { return !(s != \"a\"+\"b\") }\n"

	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": text})
	path := filepath.Join(root, "a.go")
	c := connect(t)
	c.start(t, root)

	quick := result[[]codeAction](t, actionsAt(t, c, path, text, `"a"`, quickFix))
	if len(quick) != 2 {
		t.Fatalf("got %v", titled(quick))
	}

	all := result[[]codeAction](t, actionsAt(t, c, path, text, "", sourceFixAll))
	if len(all) != 1 {
		t.Fatalf("got %v", titled(all))
	}

	// The next round has the other one.
	first := applied(t, all[0], path, text)
	c.didOpen(t, path, first)

	all = result[[]codeAction](t, actionsAt(t, c, path, first, "", sourceFixAll))
	if len(all) != 1 {
		t.Fatalf("got %v after %s", titled(all), first)
	}

	want := strings.Replace(text, `!(s != "a"+"b")`, `s == "ab"`, 1)
	if got := applied(t, all[0], path, first); got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}

func TestServe_FixesAreForTheTextAsItIs(t *testing.T) {
	const (
		saved  = "package n\n\nfunc F(a, b int) bool { return !(a != b) }\n"
		moved  = "package n\n\n// Ω😀\nfunc F(a, b int) bool { _ = \"Ω😀\"; return !(a != b) }\n"
		solved = "package n\n\nfunc F(a, b int) bool { return a == b }\n"
	)

	root := writeFiles(t, map[string]string{
		"go.mod": goModFile, "a.go": "package a\n",
		"nested/go.mod": "module example.com/n\n\ngo 1.24\n", "nested/n.go": saved,
	})
	path := filepath.Join(root, "nested/n.go")
	c := connect(t)
	c.initialize(t, map[string]any{
		"rootUri":      uriOf(root),
		"capabilities": map[string]any{"workspace": map[string]any{"workspaceEdit": map[string]any{"documentChanges": true}}},
	})

	stale := map[string]any{
		"range": span{position{2, 30}, position{2, 40}}, "severity": 4, "source": "boolsimplify", "message": "stale",
	}
	quick := func(text string) []codeAction {
		t.Helper()
		return result[[]codeAction](t, actionsAt(t, c, path, text, "!(a", quickFix))
	}

	c.didOpen(t, path, saved)
	c.change(t, path, moved)

	got := quick(moved)
	if len(got) != 1 {
		t.Fatalf("got %v", titled(got))
	}

	if v := got[0].Edit.DocumentChanges[0].TextDocument.Version; v == nil || *v != 2 {
		t.Errorf("version %v, want 2", v)
	}

	if after, want := applied(t, got[0], path, moved), strings.Replace(moved, "!(a != b)", "a == b", 1); after != want {
		t.Errorf("got %s\nwant %s", after, want)
	}

	// A diagnostic of the text before gets no answer.
	c.change(t, path, solved)

	r := c.ask(t, "textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
		"range":        stale["range"],
		"context":      map[string]any{"diagnostics": []any{stale}},
	})
	if got := result[[]codeAction](t, r); len(got) != 0 {
		t.Errorf("fixes of a stale diagnostic: %v", titled(got))
	}

	// A change on disk that nothing tells of.
	c.send(t, map[string]any{"method": "textDocument/didClose", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
	}})

	if got := quick(saved); len(got) != 1 {
		t.Fatalf("got %v", titled(got))
	}

	write(t, path, moved)

	r = actionsAt(t, c, path, moved, "!(a", sourceFixAll)
	if r.Error == nil || r.Error.Code != codeContentModified {
		t.Errorf("got %s %v, want ContentModified", r.Result, r.Error)
	}
}

func TestServe_OffersNoFixThatWouldNotCompileNorAnyWhereItCannot(t *testing.T) {
	files := map[string]string{
		"go.mod": goModFile,
		// Wrapping needs an import that the fix does not add.
		"a/a.go": "package a\n\nimport \"os\"\n\nfunc F() error {\n\t_, err := os.Open(\"\")\n\tif err != nil {\n\t\treturn err\n\t}\n\treturn nil\n}\n",
		"b/b.go": "package b\n\nfunc F(a int) bool { return !(a != 1) }\n\nfunc (\n",
		"c/c.go": "// Code generated by x. DO NOT EDIT.\n\npackage c\n\nfunc F(a int) bool { return !(a != 1) }\n",
		"d/d.go": "package d\n\nfunc F(a int) bool { return !(a != \"\") }\n",
	}
	root := writeFiles(t, files)
	c := connect(t)
	c.start(t, root)

	for name, before := range map[string]string{"a/a.go": "return err", "b/b.go": "!(a", "c/c.go": "!(a", "d/d.go": "!(a", "go.mod": ""} {
		r := actionsAt(t, c, filepath.Join(root, name), files[name], before, quickFix, sourceFixAll)
		if got := result[[]codeAction](t, r); len(got) != 0 {
			t.Errorf("%s: %v", name, titled(got))
		}
	}
}

func TestServe_QuickFixesAParameterTheModuleDoesNotReadOnceSaved(t *testing.T) {
	const text = "package a\n\ntype handler func(n, m int)\n\nfunc h(n, m int) { println(n) }\n\nvar _ handler = h\n"

	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": text})
	path := filepath.Join(root, "a.go")
	c := editor(t, root)
	c.didOpen(t, path, text)
	c.send(t, map[string]any{"method": "textDocument/didSave", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
	}})
	c.publishedFor(t, path, mentions("unusedparam"))

	want := strings.Replace(text, "func h(n, m int)", "func h(n, _ int)", 1)

	got := result[[]codeAction](t, actionsAt(t, c, path, text, "m int) {", quickFix))
	if len(got) != 1 || applied(t, got[0], path, text) != want {
		t.Fatalf("got %+v", got)
	}

	if all := result[[]codeAction](t, actionsAt(t, c, path, text, "", sourceFixAll)); len(all) != 0 {
		t.Errorf("fix all renames parameters: %v", titled(all))
	}

	c.change(t, path, "\n"+text)

	got = result[[]codeAction](t, actionsAt(t, c, path, "\n"+text, "m int) {", quickFix))
	if len(got) != 0 {
		t.Errorf("fixes of the saved text: %v", titled(got))
	}
}

func TestServe_QuickFixesOfASelectionAreBounded(t *testing.T) {
	text := "package a\n\n" + strings.Repeat("func _(x, y int) bool { return !(x != y) }\n", maxQuickFixes+5)
	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": text})
	path := filepath.Join(root, "a.go")
	c := connect(t)
	c.start(t, root)

	got := result[[]codeAction](t, c.ask(t, "textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
		"range":        span{End: position{Line: maxQuickFixes + 5}},
		"context":      map[string]any{"diagnostics": []any{}, "only": []string{quickFix}},
	}))
	if len(got) != maxQuickFixes {
		t.Errorf("got %d fixes, want %d", len(got), maxQuickFixes)
	}
}

func TestServe_QuickFixEndsItsLinesAsTheFileDoes(t *testing.T) {
	text := strings.ReplaceAll(fixable, "\n", "\r\n")
	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": text})
	path := filepath.Join(root, "a.go")
	c := connect(t)
	c.start(t, root)

	got := result[[]codeAction](t, actionsAt(t, c, path, text, "if n > 0", quickFix))
	if len(got) != 1 {
		t.Fatalf("got %+v", got)
	}

	after := edited(t, utf16Encoding, text, got[0].Edit.Changes[uriOf(path)])
	if strings.Count(after, "\n") != strings.Count(after, "\r\n") {
		t.Errorf("mixed line ends:\n%q", after)
	}
}

// An editor that asks for every action at a place gets none that edits the whole file.
func TestServe_FixAllIsOfferedOnlyWhenAskedForByKind(t *testing.T) {
	const text = "package a\n\nfunc F(s string) bool { return !(s != \"a\") }\n"

	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": text})
	path := filepath.Join(root, "a.go")
	c := connect(t)
	c.start(t, root)

	for _, only := range [][]string{nil, {quickFix}, {"source"}, {sourceFixAll}} {
		got := result[[]codeAction](t, actionsAt(t, c, path, text, "", only...))
		offered := slices.ContainsFunc(got, func(a codeAction) bool { return a.Kind == sourceFixAll })
		want := len(only) > 0 && only[0] != quickFix

		if offered != want {
			t.Errorf("only %q: fix all offered %v, want %v", only, offered, want)
		}
	}
}
