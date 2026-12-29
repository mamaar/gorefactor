package lsp

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const toNewFileKind = "refactor.extract.toNewFile"

// operatingClient starts a client that resolves actions and does the file operations named.
func operatingClient(t *testing.T, root string, operations ...string) *client {
	t.Helper()

	c := connect(t)

	r := c.ask(t, "initialize", map[string]any{
		"rootUri": uriOf(root),
		"capabilities": map[string]any{
			"textDocument": map[string]any{"codeAction": map[string]any{
				"resolveSupport": map[string]any{"properties": []string{"edit"}},
			}},
			"workspace": map[string]any{"workspaceEdit": map[string]any{
				"documentChanges": true, "resourceOperations": operations,
			}},
		},
	})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	c.send(t, map[string]any{"method": "initialized", "params": map[string]any{}})

	return c
}

// marking returns a module of files, one of which has the mark, and where it is.
func marking(t *testing.T, files map[string]string) (texts map[string]string, name string, within span) {
	t.Helper()

	texts = maps.Clone(files)
	name, within = markedFile(t, texts)

	if _, ok := texts["go.mod"]; !ok {
		texts["go.mod"] = "module example.com/a\n\ngo 1.24\n"
	}

	return texts, name, within
}

// operated applies the changes of edit, in order, to files by path below root,
// and returns the operations on files among them.
func operated(t *testing.T, edit *workspaceEdit, root string, files map[string]string) (map[string]string, []string) {
	t.Helper()

	if edit == nil {
		t.Fatal("there is no edit")
	}

	out := maps.Clone(files)
	var operations []string

	for _, d := range edit.DocumentChanges {
		if d.Kind == "rename" {
			from, to := below(t, root, d.OldURI), below(t, root, d.NewURI)

			text, ok := out[from]
			if _, taken := out[to]; !ok || taken {
				t.Fatalf("rename of %s to %s", from, to)
			}

			delete(out, from)
			out[to] = text
			operations = append(operations, "rename "+from+" "+to)

			continue
		}

		uri := d.TextDocument.URI
		if d.Kind != "" {
			uri = d.URI
		}

		name := below(t, root, uri)
		_, exists := out[name]

		if exists == (d.Kind == "create") {
			t.Fatalf("%q of %s, which exists: %v", d.Kind, name, exists)
		}

		switch d.Kind {
		case "create":
			out[name] = ""
		case "delete":
			delete(out, name)
		default:
			out[name] = edited(t, utf16Encoding, out[name], d.Edits)

			continue
		}

		operations = append(operations, d.Kind+" "+name)
	}

	return out, operations
}

// below is the file of uri, by path below root.
func below(t *testing.T, root, uri string) string {
	t.Helper()

	path, err := pathOf(uri)
	if err != nil {
		t.Fatal(err)
	}

	name, err := filepath.Rel(root, path)
	if err != nil {
		t.Fatal(err)
	}

	return filepath.ToSlash(name)
}

// offeredAt offers the actions of kind at the mark of files.
func offeredAt(t *testing.T, kind string, files map[string]string, operations ...string) (*client, []codeAction, string, map[string]string) {
	t.Helper()

	texts, name, within := marking(t, files)
	root := writeFiles(t, texts)
	c := operatingClient(t, root, operations...)

	return c, refactorActionsAt(t, c, filepath.Join(root, name), within, kind), root, texts
}

func TestServe_AMoveToANewFileCreatesItBeforeFillingIt(t *testing.T) {
	c, actions, root, _ := offeredAt(t, toNewFileKind,
		source("func |ParseHTTPHeader() {}\n\nfunc g() { ParseHTTPHeader() }\n"), "create")
	if len(actions) != 1 || actions[0].Title != "Move ParseHTTPHeader to a new file" {
		t.Fatalf("offered %v", titles(actions))
	}

	r := c.ask(t, "codeAction/resolve", actions[0])
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	var got struct {
		Edit struct {
			DocumentChanges []json.RawMessage `json:"documentChanges"`
		} `json:"edit"`
	}

	err := json.Unmarshal(r.Result, &got)
	if err != nil {
		t.Fatal(err)
	}

	path := uriOf(filepath.Join(root, "parse_http_header.go"))
	want := fmt.Sprintf(`{"kind":"create","uri":%q}`, path)

	if len(got.Edit.DocumentChanges) != 3 || string(got.Edit.DocumentChanges[0]) != want {
		t.Errorf("got %s, want %s and then two edits", r.Result, want)
	}
}

func TestServe_DeclarationsMoveToANewFile(t *testing.T) {
	const header = "// Copyright 2026 A.\n\n//go:build " + runtime.GOOS + "\n\n"

	cases := []struct {
		name  string
		files map[string]string
		// new is the file that is made, which has all of want, and left are
		// parts of the other files.
		new        string
		want, left []string
	}{
		{
			"two selected functions with their docs and imports",
			source("import (\n\t\"fmt\"\n\t\"os\"\n\t\"strings\"\n)\n\n// f prints.\n«func f() { fmt.Println() }\n\n// G joins.\nfunc G() string { return strings.Join(nil, \"\") } // trailing»\n\nfunc h() { f(); os.Exit(0) }\n"),
			"f.go", []string{"// f prints.\nfunc f()", "// G joins.\nfunc G()", "// trailing", `"fmt"`, `"strings"`},
			[]string{"import (\n\t\"os\"\n)", "func h() { f(); os.Exit(0) }"},
		},
		{
			"a type, leaving its methods in another file",
			map[string]string{
				"a.go":                      "package a\n\ntype |T struct{ n int }\n\nvar x int\n",
				"b_" + runtime.GOOS + ".go": "package a\n\n// N is n.\nfunc (t T) N() int { return t.n }\n",
			},
			"t.go", []string{"type T struct"}, []string{"var x int", "// N is n.\nfunc (t T) N()"},
		},
		{
			"a type with the methods and constructors of its file",
			map[string]string{
				"a.go": "package a\n\ntype |T struct{ n int }\n\nvar x int\n\nfunc newT() T { return T{n: 1} }\n\nfunc (t T) N() int { return t.n }\n",
				"b.go": "package a\n\nfunc otherT() T { return T{n: 2} }\n\nfunc (t T) M() {}\n",
			},
			"t.go", []string{"type T struct", "func newT() T", "func (t T) N()"},
			[]string{"var x int", "func otherT() T", "func (t T) M()"},
		},
		{
			"a type with what returns it, not what only builds one",
			map[string]string{"a.go": "package a\n\ntype |T struct{ n int }\n\nfunc newT(n int) (*T, error) { return &T{n: n}, nil }\n\nfunc one() T { t, _ := newT(1); return *t }\n\nfunc use() int { return T{n: 3}.n }\n"},
			"t.go", []string{"type T struct", "func newT(n int)", "func one() T"}, []string{"func use() int"},
		},
		{
			"a generic type with what returns it",
			source("type |N[T any] struct{ v T }\n\nfunc NewN[T any]() *N[T] { return &N[T]{} }\n\nfunc two() (N[int], int) { return N[int]{}, 2 }\n\nfunc f() {}\n"),
			"n.go", []string{"type N[T any]", "func NewN[T any]()", "func two()"}, []string{"func f()"},
		},
		{
			"a selected type without its methods",
			source("«type T struct{ n int }»\n\nfunc newT() T { return T{n: 1} }\n\nfunc (t T) N() int { return t.n }\n"),
			"t.go", []string{"type T struct"}, []string{"func newT() T", "func (t T) N()"},
		},
		{
			"variables whose initializers are harmless",
			source("import (\n\t\"errors\"\n\t\"regexp\"\n)\n\n«var (\n\terrGone = errors.New(\"gone\")\n\tword = regexp.MustCompile(`a`)\n\tsize = len([]int{int(int8(1))})\n)»\n\nfunc g() {}\n"),
			"err_gone.go", []string{"errGone = errors.New", "word"}, []string{"func g()"},
		},
		{
			"variables that read nothing when they are initialized",
			source("var counter int\n\n«var next = func() int { return counter }\n\nvar at = &counter»\n\nfunc g() {}\n"),
			"next.go", []string{"var next = func()", "var at = &counter"}, []string{"var counter int"},
		},
		{
			"a method alone",
			source("type T struct{}\n\nfunc (T) |DoIt() {}\n"),
			"do_it.go", []string{"func (T) DoIt()"}, []string{"type T struct{}"},
		},
		{
			"the whole of an iota group by one of its names",
			source("type c int\n\n// The colours.\nconst (\n\tred c = iota\n\t|green\n)\n"),
			"red.go", []string{"// The colours.\nconst (\n\tred c = iota\n\tgreen\n)"}, []string{"type c int"},
		},
		{
			"a selected group with its own comments",
			source("var y int\n\n«// The types.\ntype (\n\t// A is one.\n\tA int\n\n\t// loose\n\n\tB int\n)»\n"),
			"a1.go", []string{"// The types.\ntype (", "// A is one.", "// loose", "B int\n)"}, []string{"var y int"},
		},
		{
			"one of a group that stands alone",
			source("var (\n\t// x is x.\n\t|x = 1\n\ty = 2\n)\n"),
			"x.go", []string{"// x is x.\nvar x = 1"}, []string{"y = 2"},
		},
		{
			"a test stays a test",
			map[string]string{
				"a.go":      "package a\n",
				"a_test.go": "package a\n\nimport \"testing\"\n\nfunc Test|Parse(t *testing.T) {}\n\nfunc helper() {}\n",
			},
			"test_parse_test.go", []string{"func TestParse(t *testing.T)", `"testing"`}, []string{"func helper()"},
		},
		{
			"a constrained file, with its header and its name's suffix",
			map[string]string{
				"a.go":                      "package a\n",
				"b_" + runtime.GOOS + ".go": header + "// Package doc.\npackage a\n\nfunc |f() {}\n\nfunc g() { f() }\n",
				"b_plan9.go":                "package a\n\nfunc f() {}\n\nfunc g() { f() }\n",
			},
			"f_" + runtime.GOOS + ".go", []string{header + "package a\n\nfunc f() {}"}, []string{"// Package doc.\npackage a"},
		},
		{
			"a name that is taken, in another case",
			map[string]string{"a.go": "package a\n\nfunc |F() {}\n\nfunc g() {}\n", "F.go": "package a\n"},
			"f1.go", []string{"func F()"}, nil,
		},
		{
			"a name that would say where the file is built",
			source("func |runOn_linux() {}\n\nfunc g() {}\n"),
			"run_on_linux1.go", []string{"func runOn_linux()"}, nil,
		},
		{
			"a name that would make a test file",
			source("func |runTest() {}\n\nfunc g() {}\n"),
			"run_test1.go", []string{"func runTest()"}, nil,
		},
		{
			"line ends of CRLF",
			map[string]string{"a.go": "package a\r\n\r\n// F.\r\nfunc |F() {\r\n}\r\n\r\nfunc g() {}\r\n"},
			"f.go", []string{"package a\r\n\r\n// F.\r\nfunc F() {\r\n}\r\n"}, nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, actions, root, files := offeredAt(t, toNewFileKind, tc.files, "create", "delete")
			if len(actions) != 1 {
				t.Fatalf("offered %v", titles(actions))
			}

			a := result[codeAction](t, c.ask(t, "codeAction/resolve", actions[0]))
			changed, operations := operated(t, a.Edit, root, files)

			if !slices.Equal(operations, []string{"create " + tc.new}) {
				t.Fatalf("got %v, want %s made", operations, tc.new)
			}

			for _, want := range tc.want {
				if !strings.Contains(changed[tc.new], want) {
					t.Errorf("no %q in %s:\n%q", want, tc.new, changed[tc.new])
				}
			}

			var others strings.Builder

			for name, text := range changed {
				if name != tc.new {
					others.WriteString(text)
				}
			}

			for _, want := range tc.left {
				if !strings.Contains(others.String(), want) {
					t.Errorf("no %q left in\n%q", want, others.String())
				}
			}

			compiles(t, changed)
		})
	}
}

func TestServe_AMoveToANewFileIsNotOfferedWhereItWouldBeRefused(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
	}{
		{"nothing would be left", source("func |f() {}\n")},
		{"everything is selected", source("«func f() {}\n\nvar x int»\n")},
		{"only a type and its methods", source("type |T int\n\nfunc (T) f() {}\n")},
		{"part of a declaration is selected", source("func f() «{}\n\nfunc g() {}»\n\nfunc h() {}\n")},
		{"an import is selected", source("«import \"os\"\n\nvar x = os.Args»\n\nvar y int\n")},
		{"init", source("func |init() {}\n\nfunc g() {}\n")},
		{"a blank variable", source("«var _ = 1»\n\nfunc g() {}\n")},
		{"an embedded file", source("import _ \"embed\"\n\n//go:embed a.txt\nvar |text string\n\nfunc g() {}\n")},
		{"a file that imports C", source("import \"C\"\n\nfunc |f() {}\n\nfunc g() {}\n")},
		{"a linkname directive", source("import _ \"unsafe\"\n\n//go:linkname f runtime.f\nfunc |f()\n\nfunc g() {}\n")},
		{"a method whose line a comment shares", source("type |T int\n\nfunc (T) f() {} /* starts\nhere */\n\nvar y int\n")},
		{"declarations that share a line", source("var |x = 1; var y = 2\n\nfunc g() {}\n")},
		{"a file that the default build leaves out", map[string]string{"a.go": "package a\n", "b_plan9.go": "package a\n\nfunc |f() {}\n\nfunc g() {}\n"}},
		{"a file that no build has", map[string]string{"a.go": "package a\n", "b.go": "//go:build ignore\n\npackage a\n\nfunc |f() {}\n\nfunc g() {}\n"}},
		{"an external test file", map[string]string{"a.go": "package a\n", "a_test.go": "package a_test\n\nfunc |f() {}\n\nfunc g() {}\n"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, actions, _, _ := offeredAt(t, toNewFileKind, tc.files, "create", "delete")
			if len(actions) != 0 {
				t.Errorf("offered %v", titles(actions))
			}
		})
	}

	t.Run("the client cannot create files", func(t *testing.T) {
		_, actions, _, _ := offeredAt(t, toNewFileKind, source("func |f() {}\n\nfunc g() {}\n"))
		if len(actions) != 0 {
			t.Errorf("offered %v", titles(actions))
		}
	})
}

func TestServe_AMoveToANewFileSaysWhyItRefuses(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{
			"a variable whose initializer calls a function",
			source("var |x = next()\n\nvar y = next()\n\nfunc next() int { return 1 }\n"),
			"next()",
		},
		{
			"a call in the arguments of a harmless one",
			source("import \"errors\"\n\nvar |x = errors.New(name())\n\nvar y = name()\n\nfunc name() string { return \"\" }\n"),
			"name()",
		},
		{
			"a variable that reads what another initializer writes",
			source("var env = map[string]string{}\n\nvar |home = env[\"HOME\"]\n\nvar loaded = load()\n\nfunc load() bool { env[\"HOME\"] = \"/\"; return true }\n"),
			`home is initialized at a.go:5 from env["HOME"]`,
		},
		{
			"a variable that a staying initializer that does something reads",
			source("var |b = 5\n\nvar x = log(b)\n\nvar y = log(1)\n\nfunc log(v int) int { println(v); return v }\n"),
			"y at a.go:7 would be initialized before x at a.go:5",
		},
		{
			"a variable without a value that a function of an initializer reads",
			source("var |b int\n\nvar x = first()\n\nvar y = second()\n\nfunc first() int { println(b); return b }\n\nfunc second() int { println(); return 0 }\n"),
			"y at a.go:7 would be initialized before x at a.go:5",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, actions, _, _ := offeredAt(t, toNewFileKind, tc.files, "create", "delete")
			if len(actions) != 1 {
				t.Fatalf("offered %v", titles(actions))
			}

			r := c.ask(t, "codeAction/resolve", actions[0])
			if r.Error == nil || !strings.Contains(r.Error.Message, tc.want) {
				t.Errorf("got %s %v, want a refusal with %q", r.Result, r.Error, tc.want)
			}
		})
	}
}

func TestServe_ASafeDeleteThatEmptiesAFileDeletesIt(t *testing.T) {
	files := map[string]string{"a.go": "package a\n\nfunc |f() {}\n", "b.go": "package a\n"}

	t.Run("by an operation after the edits", func(t *testing.T) {
		c, actions, root, texts := offeredAt(t, safeDeleteKind, files, "delete")

		r := c.ask(t, "codeAction/resolve", actions[0])
		a := result[codeAction](t, r)

		want := fmt.Sprintf(`"documentChanges":[{"kind":"delete","uri":%q}]`, uriOf(filepath.Join(root, "a.go")))
		if !strings.Contains(string(r.Result), want) {
			t.Errorf("got %s, want %s", r.Result, want)
		}

		changed, _ := operated(t, a.Edit, root, texts)
		compiles(t, changed)
	})

	refusals := []struct {
		name string
		// meddle changes the file a.go at path after the offer.
		meddle func(t *testing.T, c *client, path string)
		want   string
	}{
		{"unsaved text", func(t *testing.T, c *client, path string) {
			t.Helper()
			c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
				"textDocument": map[string]any{"uri": uriOf(path), "languageId": "go", "version": 1, "text": "package a\n\nfunc f() { println() }\n"},
			}})
		}, "unsaved changes"},
		{"a change on disk that nothing told of", func(t *testing.T, _ *client, path string) {
			t.Helper()

			err := os.WriteFile(path, []byte("package a\n\nfunc f() {}\n\nfunc kept() {}\n"), 0o600)
			if err != nil {
				t.Fatal(err)
			}
		}, "changed"},
	}

	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			texts, name, within := marking(t, files)
			root := writeFiles(t, texts)
			c := operatingClient(t, root, "delete")
			path := filepath.Join(root, name)

			// Plan once, so that the planner holds the text of the disk.
			first := refactorActionsAt(t, c, path, within, safeDeleteKind)
			result[codeAction](t, c.ask(t, "codeAction/resolve", first[0]))

			tc.meddle(t, c, path)

			again := refactorActionsAt(t, c, path, within, safeDeleteKind)
			r := c.ask(t, "codeAction/resolve", again[0])

			if r.Error == nil || !strings.Contains(r.Error.Message, tc.want) {
				t.Errorf("got %s %v, want a refusal with %q", r.Result, r.Error, tc.want)
			}
		})
	}

	t.Run("not one that a blank import needs", func(t *testing.T) {
		c, actions, root, texts := offeredAt(t, safeDeleteKind, map[string]string{
			"a.go":   "package a\n\nimport _ \"example.com/a/b\"\n",
			"b/b.go": "package b\n\nfunc |f() {}\n",
		}, "delete")

		a := result[codeAction](t, c.ask(t, "codeAction/resolve", actions[0]))
		changed, operations := operated(t, a.Edit, root, texts)

		if len(operations) != 0 {
			t.Errorf("got %v, want the file kept", operations)
		}

		compiles(t, changed)
	})
}

func TestServe_ANewFileTakesOnlyTheConstraintAndLicenseOfTheOld(t *testing.T) {
	cases := []struct{ name, header, want string }{
		{"directives of their own", "//go:debug panicnil=1\n\n//go:generate echo hi\n\n// A note.\n\n", ""},
		{"directives beside the license", "// Copyright 2026 A.\n//go:generate echo hi\n//nolint:all\n\n", "// Copyright 2026 A.\n\n"},
		{"directives in the package doc", "// Package main is.\n//\n//go:debug panicnil=1\n", ""},
		{"a block license", "/*\nSPDX-License-Identifier: MIT\n*/\n\n", "/*\nSPDX-License-Identifier: MIT\n*/\n\n"},
		{"a holder by a sign", "// (C) 2020 A.\n\n", "// (C) 2020 A.\n\n"},
		{"a holder by another sign", "// \u00a9 2020 A.\n\n", "// \u00a9 2020 A.\n\n"},
		{"small letters", "// copyright 2020 A.\n\n", "// copyright 2020 A.\n\n"},
		{"a license that names no holder", "// This file is part of A.\n// Its License is MIT.\n\n", "// This file is part of A.\n// Its License is MIT.\n\n"},
		{"package documentation that speaks of licenses", "// Package main checks license keys.\n", ""},
		{"a constraint among directives", "//go:generate echo hi\n//go:build " + runtime.GOOS + "\n\n", "//go:build " + runtime.GOOS + "\n\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := map[string]string{"main.go": tc.header + "package main\n\nfunc |f() {}\n\nfunc main() { f() }\n"}
			c, actions, root, files := offeredAt(t, toNewFileKind, src, "create")

			a := result[codeAction](t, c.ask(t, "codeAction/resolve", actions[0]))
			changed, _ := operated(t, a.Edit, root, files)

			want := tc.want + "package main\n\nfunc f() {}\n"
			if changed["f.go"] != want {
				t.Errorf("f.go = %q, want %q", changed["f.go"], want)
			}
		})
	}
}

func TestServe_ASafeDeleteKeepsTheFileThatABlankImportNeeds(t *testing.T) {
	for name, importer := range map[string]string{
		"a string":                   "package c\n\nimport _ \"example.com/a\"\n",
		"backquotes":                 "package c\n\nimport _ `example.com/a`\n",
		"a file that nothing builds": "//go:build ignore\n\npackage c\n\nimport _ \"example.com/a\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			src := map[string]string{"a.go": "package a\n\nfunc |f() {}\n", "c/c.go": importer, "c/d.go": "package c\n"}
			c, actions, root, files := offeredAt(t, safeDeleteKind, src, "delete")

			a := result[codeAction](t, c.ask(t, "codeAction/resolve", actions[0]))
			changed, operations := operated(t, a.Edit, root, files)

			if len(operations) != 0 || changed["a.go"] != "package a\n" {
				t.Errorf("%v, a.go = %q", operations, changed["a.go"])
			}
		})
	}
}
