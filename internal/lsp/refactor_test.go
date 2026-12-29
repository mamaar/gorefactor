package lsp

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// refactorClient starts a client that resolves actions, unless resolves is false.
func refactorClient(t *testing.T, root string, resolves bool) *client {
	t.Helper()

	return disabledClient(t, root, resolves, false)
}

// disabledClient is refactorClient for a client that may also show actions as disabled.
func disabledClient(t *testing.T, root string, resolves, disabled bool) *client {
	t.Helper()

	c := connect(t)
	properties := []string{}

	if resolves {
		properties = []string{"edit"}
	}

	r := c.ask(t, "initialize", map[string]any{
		"rootUri": uriOf(root),
		"capabilities": map[string]any{
			"textDocument": map[string]any{"codeAction": map[string]any{
				"resolveSupport": map[string]any{"properties": properties}, "disabledSupport": disabled,
			}},
			"workspace": map[string]any{"workspaceEdit": map[string]any{"documentChanges": true}},
		},
	})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	c.send(t, map[string]any{"method": "initialized", "params": map[string]any{}})

	return c
}

// marked takes the «» around the selection, or the | of the cursor, out of src.
func markedSelection(t *testing.T, src string) (text string, within span) {
	t.Helper()

	from, to := "«", "»"
	if !strings.Contains(src, from) {
		from, to = "|", ""
	}

	before, rest, ok := strings.Cut(src, from)
	if !ok {
		t.Fatalf("nothing is marked in %q", src)
	}

	selected, after := "", rest
	if to != "" {
		selected, after, _ = strings.Cut(rest, to)
	}

	text = before + selected + after

	return text, span{
		Start: utf16Encoding.position([]byte(text), len(before)),
		End:   utf16Encoding.position([]byte(text), len(before)+len(selected)),
	}
}

func refactorActionsAt(t *testing.T, c *client, path string, within span, only ...string) []codeAction {
	t.Helper()

	context := map[string]any{"diagnostics": []any{}}
	if len(only) > 0 {
		context["only"] = only
	}

	return result[[]codeAction](t, c.ask(t, "textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)}, "range": within, "context": context,
	}))
}

func kinds(actions []codeAction) []string {
	out := []string{}

	for _, a := range actions {
		if strings.HasPrefix(a.Kind, "refactor.") {
			out = append(out, a.Kind)
		}
	}

	return out
}

// refactored returns the files that the edit of a changes, by path below root.
func refactored(t *testing.T, a codeAction, root string, texts map[string]string) map[string]string {
	t.Helper()

	if a.Edit == nil {
		t.Fatalf("%s has no edit", a.Title)
	}

	body, err := json.Marshal(a.Edit)
	if err != nil {
		t.Fatal(err)
	}

	return renamed(t, reply{Result: body}, root, texts)
}

type refactorCase struct {
	name, kind string
	// a.go has the mark; the other files are as they are.
	files map[string]string
	want  []string // parts of the changed files
}

var refactorCases = []refactorCase{
	{
		"add a context to a method", "refactor.rewrite.addContext",
		map[string]string{"a.go": "package a\n\ntype T struct{}\n\nfunc (T) |f() {}\n\nfunc g(t T) { t.f() }\n"},
		[]string{"func (T) f(ctx context.Context)", "func g(ctx context.Context, t T) { t.f(ctx) }"},
	},
	{
		"extract function", "refactor.extract.function",
		map[string]string{"a.go": "package a\n\nfunc f(n int) int {\n\tsum := 0\n\t«for i := range n {\n\t\tsum += i // each\n\t}» // all\n\n\treturn sum\n}\n"},
		[]string{"sum = extracted(n, sum)", "sum += i // each", "} // all"},
	},
	{
		"extract function, a name that is taken", "refactor.extract.function",
		map[string]string{
			"a.go":         "package a\n\nfunc f() {\n\t«println(1)»\n}\n",
			"b_windows.go": "package a\n\nfunc extracted() {}\n",
		},
		[]string{"func extracted1()"},
	},
	{
		"extract function from the comment above to one after", "refactor.extract.function",
		map[string]string{"a.go": "package a\n\nfunc f() {\n\t«// above\n\tprintln(1)\n\t/* after */»\n}\n"},
		[]string{"// above\n\textracted()\n\t/* after */", "func extracted() {\n\tprintln(1)\n}"},
	},
	{
		"extract method", "refactor.extract.method",
		map[string]string{"a.go": "package a\n\ntype T struct{ n int }\n\nfunc (t T) f() int {\n\t«t.n++»\n\n\treturn t.n\n}\n"},
		[]string{"t = t.extracted()", "func (t T) extracted() T"},
	},
	{
		"extract variable, the second of two alike", "refactor.extract.variable",
		map[string]string{"a.go": "package a\n\nfunc f(a, b int) {\n\tprintln(a*b, «a*b»)\n}\n"},
		[]string{"value := a * b\n\tprintln(a*b, value)"},
	},
	{
		"extract constant", "refactor.extract.constant",
		map[string]string{"a.go": "package a\n\nfunc f() {\n\tprintln(\"a|b\")\n}\n"},
		[]string{`const constant = "ab"`, "println(constant)"},
	},
	{
		"extract interface", "refactor.extract.interface",
		map[string]string{"a.go": "package a\n\ntype T| struct{}\n\nfunc (T) F() {}\n", "b.go": "package a\n\nfunc (T) G(int) string { return \"\" }\n"},
		[]string{"type TInterface interface {\n\tF()\n\tG(int) string\n}"},
	},
	{
		"inline variable", "refactor.inline.variable",
		map[string]string{"a.go": "package a\n\nfunc f(a int) {\n\tx := a + 1 // one more\n\tprintln(|x * 2)\n}\n"},
		[]string{"// one more", "println((a + 1) * 2)"},
	},
	{
		"inline one call of two", "refactor.inline.call",
		map[string]string{
			"a.go": "package a\n\nfunc f() {\n\tprintln(double(1), dou|ble(2))\n}\n",
			"b.go": "package a\n\nfunc double(n int) int { return n * 2 }\n",
		},
		[]string{"println(double(1), 2*2)"},
	},
	{
		"inline a method", "refactor.inline.call",
		map[string]string{"a.go": "package a\n\ntype T struct{ n int }\n\nfunc (t T) get() int { return t.n }\n\nfunc f(t T) {\n\tprintln(t.g|et())\n}\n"},
		[]string{"println(t.n)"},
	},
	{
		"remove a parameter", "refactor.rewrite.removeParam",
		map[string]string{
			"a.go": "package a\n\nfunc F(a int, |b string) int { return a }\n",
			"b.go": "package a\n\nvar _ = F(1, \"x\")\n",
		},
		[]string{"func F(a int) int", "var _ = F(1)"},
	},
	{
		"move a parameter left", "refactor.rewrite.moveParamLeft",
		map[string]string{
			"a.go":          "package a\n\ntype T struct{}\n\nfunc (T) F(a int, |b string) {}\n",
			"a_test.go":     "package a\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { T{}.F(1, \"x\") }\n",
			"sub/go.mod":    "module example.com/a/sub\n\ngo 1.24\n",
			"sub/unused.go": "package sub\n",
		},
		[]string{"F(b string, a int)", `T{}.F("x", 1)`},
	},
	{
		"move a parameter right", "refactor.rewrite.moveParamRight",
		map[string]string{"a.go": "package a\n\nfunc f(|a int, b string) {}\n\nfunc g() { f(1, \"é𝄞\") }\n"},
		[]string{"func f(b string, a int)", `f("é𝄞", 1)`},
	},
	{
		"group parameters", "refactor.rewrite.groupParams",
		map[string]string{"a.go": "package a\n\nfunc f(«a int, b string», c bool) { println(a, b, c) }\n\nfunc g() { f(1, \"x\", true) }\n"},
		[]string{"type fParams struct", "params.a", "f(fParams{a: 1, b: \"x\"}, true)"},
	},
	{
		"safe delete a function", "refactor.rewrite.safeDelete",
		map[string]string{"a.go": "package a\n\n// f does nothing.\nfunc |f() {}\n\nfunc g() {}\n"},
		[]string{"package a\n\nfunc g() {}\n"},
	},
	{
		"safe delete a method", "refactor.rewrite.safeDelete",
		map[string]string{"a.go": "package a\n\ntype T struct{}\n\nfunc (T) |f() {}\n"},
		[]string{"type T struct{}\n"},
	},
	{
		"inline every call of a function", "refactor.inline.callAll",
		map[string]string{
			"a.go": "package a\n\nfunc f() {\n\tprintln(dou|ble(1), double(2))\n}\n",
			"b.go": "package a\n\nfunc double(n int) int { return n * 2 }\n\nvar v = double(3)\n",
		},
		[]string{"println(1*2, 2*2)", "var v = 3 * 2", "func double(n int) int"},
	},
	{
		"inline every call of a method from its declaration", "refactor.inline.callAll",
		map[string]string{
			"a.go":      "package a\n\ntype T struct{ N int }\n\nfunc (t T) |Get() int { return t.N }\n",
			"b/b.go":    "package b\n\nimport \"example.com/a\"\n\nfunc F(t a.T) {\n\tprintln(t.Get())\n}\n",
			"a_test.go": "package a\n\nfunc g(t T) { println(t.Get()) }\n",
		},
		[]string{"func g(t T) { println(t.N) }", "\tprintln(t.N)\n}"},
	},
	{
		"add a context to a function and its callers", "refactor.rewrite.addContext",
		map[string]string{
			"a.go": "package a\n\nfunc |F() {}\n",
			"b.go": "package a\n\nfunc g() { F() }\n",
		},
		[]string{"func F(ctx context.Context) {}", "func g(ctx context.Context) { F(ctx) }", `import "context"`},
	},
	{
		"a generic function", "refactor.inline.variable",
		map[string]string{"a.go": "package a\n\nfunc f[T any](v []T) {\n\t/* é𝄞 */ n := len(v)\n\tprintln(|n)\n}\n"},
		[]string{"println(len(v))", "/* é𝄞 */"},
	},
}

func TestServe_RefactorsWhatIsSelected(t *testing.T) {
	for _, tc := range refactorCases {
		t.Run(tc.name, func(t *testing.T) {
			files := maps.Clone(tc.files)
			text, within := markedSelection(t, files["a.go"])
			files["a.go"] = text
			files["go.mod"] = "module example.com/a\n\ngo 1.24\n"

			root := writeFiles(t, files)
			c := refactorClient(t, root, true)
			path := filepath.Join(root, "a.go")

			actions := refactorActionsAt(t, c, path, within, "refactor")

			i := slices.IndexFunc(actions, func(a codeAction) bool { return a.Kind == tc.kind })
			if i < 0 {
				t.Fatalf("offered %v", kinds(actions))
			}

			if actions[i].Edit != nil {
				t.Error("the edit comes before the action is resolved")
			}

			resolved := result[codeAction](t, c.ask(t, "codeAction/resolve", actions[i]))
			changed := refactored(t, resolved, root, files)

			all := strings.Join(slices.Collect(maps.Values(changed)), "\n")
			for _, want := range tc.want {
				if !strings.Contains(all, want) {
					t.Errorf("no %q in\n%s", want, all)
				}
			}
		})
	}
}

func TestServe_RefactorsTheUnsavedTextOfEveryFile(t *testing.T) {
	root := writeFiles(t, map[string]string{
		"go.mod": "module example.com/a\n\ngo 1.24\n",
		"a.go":   "package a\n\nfunc F(a int, b string) {}\n",
		"b.go":   "package a\n",
	})
	c := refactorClient(t, root, true)
	a, b := filepath.Join(root, "a.go"), filepath.Join(root, "b.go")
	text, within := markedSelection(t, "package a\n\n// moved\nfunc F(a int, |b string) {}\n")
	texts := map[string]string{"a.go": text, "b.go": "package a\n\nfunc g() { F(1, \"x\") }\n"}

	open := func(path, text string) {
		c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
			"textDocument": map[string]any{"uri": uriOf(path), "languageId": "go", "version": 7, "text": text},
		}})
	}
	open(a, texts["a.go"])
	open(b, texts["b.go"])

	action := refactorActionsAt(t, c, a, within, "refactor.rewrite.removeParam")[0]
	resolved := result[codeAction](t, c.ask(t, "codeAction/resolve", action))

	for _, d := range resolved.Edit.DocumentChanges {
		if d.TextDocument.Version == nil || *d.TextDocument.Version != 7 {
			t.Errorf("version of %s = %v", d.TextDocument.URI, d.TextDocument.Version)
		}
	}

	changed := refactored(t, resolved, root, texts)
	if !strings.Contains(changed["b.go"], "F(1)") {
		t.Errorf("b.go = %q", changed["b.go"])
	}

	// An action offered for another text is not resolved against this one.
	c.send(t, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
		"textDocument":   map[string]any{"uri": uriOf(a), "version": 8},
		"contentChanges": []map[string]any{{"text": "package a\n\nfunc F(a int, b string) {}\n"}},
	}})

	r := c.ask(t, "codeAction/resolve", action)
	if r.Error == nil || r.Error.Code != codeContentModified {
		t.Errorf("resolve after an edit = %+v", r.Error)
	}
}

func TestServe_RefactorActionsGiveTheirReason(t *testing.T) {
	text, within := markedSelection(t, "package a\n\nfunc F(a, |b int) {}\n")
	root := writeFiles(t, map[string]string{
		"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text,
		"b/b.go": "package b\n\nimport \"example.com/a\"\n\nvar g = a.F\n",
	})
	path := filepath.Join(root, "a.go")

	t.Run("on resolving", func(t *testing.T) {
		c := refactorClient(t, root, true)
		action := refactorActionsAt(t, c, path, within, "refactor.rewrite.moveParamLeft")[0]

		r := c.ask(t, "codeAction/resolve", action)
		if r.Error == nil || !strings.Contains(r.Error.Message, "func value") {
			t.Errorf("resolve = %+v %s", r.Error, r.Result)
		}
	})

	t.Run("a client that cannot resolve", func(t *testing.T) {
		c := refactorClient(t, root, false)

		if got := kinds(refactorActionsAt(t, c, path, within)); len(got) != 0 {
			t.Errorf("unasked: %v", got)
		}

		if got := kinds(refactorActionsAt(t, c, path, within, "refactor.rewrite")); !slices.Equal(got, []string{}) {
			t.Errorf("a refused plan is offered: %v", got)
		}
	})

	t.Run("a client that cannot resolve gets the edit", func(t *testing.T) {
		text := "package a\n\nfunc f(a, b int) {}\n"
		root := writeFiles(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text})
		path := filepath.Join(root, "a.go")
		c := refactorClient(t, root, false)

		actions := refactorActionsAt(t, c, path, within, "refactor.rewrite.removeParam")
		if len(actions) != 1 {
			t.Fatalf("offered %v", kinds(actions))
		}

		refactored(t, actions[0], root, map[string]string{"a.go": text})
	})
}

func TestServe_InliningAConversionToATypeParameterKeepsWhatItRead(t *testing.T) {
	text, within := markedSelection(t, "package a\n\nfunc f[S ~string](b []byte) S {\n\t|key := S(b)\n\tb[0] = 'z'\n\treturn key\n}\n")
	root := writeFiles(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text})
	c := refactorClient(t, root, true)

	for _, action := range refactorActionsAt(t, c, filepath.Join(root, "a.go"), within, "refactor.inline") {
		if r := c.ask(t, "codeAction/resolve", action); r.Error == nil {
			t.Errorf("%s is accepted: %s", action.Title, r.Result)
		}
	}
}

func TestServe_ActionsAreOfferedOnlyWhereTheyApply(t *testing.T) {
	cases := []struct {
		name, src string
		want      []string
	}{
		{"nothing at the cursor", "package a\n\nfunc f() {\n\t|\n}\n", []string{}},
		{"half a statement", "package a\n\nfunc f() {\n\tprint«ln(1)»\n}\n", []string{"refactor.extract.function"}},
		{"a syntax error", "package a\n\nfunc f() {\n\t«println(1)»\n", []string{}},
		{"a builtin", "package a\n\nfunc f() {\n\tprin|tln(1)\n}\n", []string{}},
		{"an import path", "package a\n\nimport _ \"o|s\"\n", []string{}},
		{"the only parameter", "package a\n\nfunc f(|a int) {}\n", []string{"refactor.rewrite.removeParam"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text, within := markedSelection(t, tc.src)
			root := writeFiles(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text})
			c := refactorClient(t, root, true)

			got := kinds(refactorActionsAt(t, c, filepath.Join(root, "a.go"), within))
			if !slices.Equal(got, tc.want) {
				t.Errorf("offered %v, want %v", got, tc.want)
			}
		})
	}
}

func TestServe_RefactorKeepsCarriageReturns(t *testing.T) {
	text, within := markedSelection(t, "package a\r\n\r\nfunc f(n int) {\r\n\t«println(n)»\r\n}\r\n")
	root := writeFiles(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text})
	c := refactorClient(t, root, true)

	action := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within, "refactor.extract.function")[0]
	resolved := result[codeAction](t, c.ask(t, "codeAction/resolve", action))
	got := refactored(t, resolved, root, map[string]string{"a.go": text})["a.go"]

	if strings.Count(got, "\n") != strings.Count(got, "\r\n") || !strings.Contains(got, "\textracted(n)\r\n") {
		t.Errorf("got %q", got)
	}
}

// A file the planners leave out for its syntax error may call the function.
func TestServe_ChangingASignatureHeedsAFileThatDoesNotParse(t *testing.T) {
	text, within := markedSelection(t, "package a\n\nfunc F(a, |b int) {}\n")
	root := writeFiles(t, map[string]string{
		"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text, "b.go": "package a\n\nfunc g() { F(1, 2) \n",
	})
	c := refactorClient(t, root, true)

	action := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within, "refactor.rewrite.removeParam")[0]

	r := c.ask(t, "codeAction/resolve", action)
	if r.Error == nil || !strings.Contains(r.Error.Message, "b.go has a syntax error") {
		t.Errorf("resolve = %+v %s", r.Error, r.Result)
	}
}

func TestServe_ChangingASignatureSaysWhichGeneratedFilesItEdits(t *testing.T) {
	texts := map[string]string{
		"a.go":   "package a\n\nfunc f(|a int, b string) {}\n",
		"gen.go": "// Code generated by x. DO NOT EDIT.\n\npackage a\n\nfunc gen() { f(1, \"a\") }\n",
	}
	text, within := markedSelection(t, texts["a.go"])
	texts["a.go"] = text
	c, root := renaming(t, texts, true)

	// A client that cannot resolve gets the edit, so asking plans it.
	c.send(t, map[string]any{"id": 77, "method": "textDocument/codeAction", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(filepath.Join(root, "a.go"))}, "range": within,
		"context": map[string]any{"diagnostics": []any{}, "only": []string{"refactor.rewrite.moveParamRight"}},
	}})

	shown := c.asked(t, "window/showMessage")
	if !strings.Contains(string(shown.Params), "gen.go") {
		t.Errorf("message %s, want one that names gen.go", shown.Params)
	}
}

func TestServe_ARefusalByTheTypeCheckReadsAsOneLine(t *testing.T) {
	text, within := markedSelection(t, "package a\n\nimport \"example.com/a/b\"\n\nvar v = b.T{}.|N()\n")
	root := writeTree(t, map[string]string{
		"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text,
		"b/b.go": "package b\n\ntype T struct{ n int }\n\nfunc (t T) N() int { return t.n }\n",
	})
	c := refactorClient(t, root, true)
	action := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within, "refactor.inline.call")[0]

	r := c.ask(t, "codeAction/resolve", action)
	if r.Error == nil {
		t.Fatalf("not refused: %s", r.Result)
	}

	first, _, _ := strings.Cut(r.Error.Message, "\n")
	if strings.Contains(first, root) || !strings.Contains(first, "a.go:5:") {
		t.Errorf("message starts %q", first)
	}
}

// A file that gofmt has not seen gets no line that is out of place.
func TestServe_ExtractingFromAFileThatIsNotFormatted(t *testing.T) {
	text, within := markedSelection(t, "package a\n\nfunc f() {\n  «println(1)»\n}\n\n")
	root := writeTree(t, map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text})
	c := refactorClient(t, root, false)

	actions := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within, "refactor.extract.function")
	if len(actions) != 1 {
		t.Fatalf("offered %v", kinds(actions))
	}

	got := refactored(t, actions[0], root, map[string]string{"a.go": text})["a.go"]

	want := "package a\n\nfunc f() {\n  extracted()\n}\n\nfunc extracted() {\n\tprintln(1)\n}\n\n"
	if got != want {
		t.Errorf("a.go = %q, want %q", got, want)
	}
}
