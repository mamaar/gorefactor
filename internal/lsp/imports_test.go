package lsp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTree writes files, by slash path, into a new folder.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()

	root := t.TempDir()

	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))

		err := os.MkdirAll(filepath.Dir(path), 0o755)
		if err != nil {
			t.Fatal(err)
		}

		write(t, path, content)
	}

	return root
}

// organizedText is text as the file at path after source.organizeImports.
func organizedText(t *testing.T, c *client, path, text string) string {
	t.Helper()

	r := c.ask(t, "textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
		"range":        span{},
		"context":      map[string]any{"diagnostics": []any{}, "only": []string{organizeImports}},
	})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	var actions []codeAction

	err := json.Unmarshal(r.Result, &actions)
	if err != nil {
		t.Fatal(err)
	}

	if len(actions) == 0 {
		return text
	}

	return edited(t, utf16Encoding, text, actions[0].Edit.Changes[uriOf(path)])
}

func TestServe_OrganizeImportsAddsAndRemoves(t *testing.T) {
	modcache := writeTree(t, map[string]string{
		"example.com/!dep@v1.0.0/go.mod":               "module example.com/Dep\n\ngo 1.22\n",
		"example.com/!dep@v1.0.0/go-shape/shape.go":    "package shape\n\nfunc Area() {}\n\nfunc Volume() {}\n",
		"example.com/!dep@v1.0.0/strings/strings.go":   "package strings\n\nfunc Repeat() {}\n\nfunc Own() {}\n",
		"example.com/!dep@v1.0.0/internal/in/in.go":    "package in\n\nfunc Hidden() {}\n",
		"example.com/!dep@v1.0.0/twice/a/twice.go":     "package twice\n\nfunc F() {}\n",
		"example.com/indirect@v1.0.0/go.mod":           "module example.com/indirect\n\ngo 1.22\n",
		"example.com/indirect@v1.0.0/shape/shape.go":   "package shape\n\nfunc Area() {}\n",
		"example.com/unrequired@v1.0.0/go.mod":         "module example.com/unrequired\n\ngo 1.22\n",
		"example.com/unrequired@v1.0.0/nowhere/a.go":   "package nowhere\n\nfunc F() {}\n",
		"example.com/other@v1.0.0/go.mod":              "module example.com/other\n\ngo 1.22\n",
		"example.com/other@v1.0.0/twice/twice.go":      "package twice\n\nfunc F() {}\n",
		"example.com/other@v1.0.0/unbuilt/unbuilt.go":  "//go:build ignore\n\npackage unbuilt\n\nfunc F() {}\n",
		"example.com/other@v1.0.0/generic/generics.go": "package generic\n\ntype List[T any] []T\n",
	})
	t.Setenv("GOMODCACHE", modcache)
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOWORK", "")

	root := writeTree(t, map[string]string{
		"go.mod": "module example.com/a\n\ngo 1.22\n\nrequire (\n\texample.com/Dep v1.0.0\n\texample.com/other v1.0.0\n" +
			"\texample.com/indirect v1.0.0 // indirect\n\texample.com/absent v1.0.0\n)\n",
		"a.go":                      "package a\n",
		"alias.go":                  "package a\n\nimport gostrings \"strings\"\n\nvar _ = gostrings.ToLower\n",
		"decl.go":                   "package a\n\nvar declared struct{ F int }\n",
		"strings/strings.go":        "package strings\n\nfunc Own() {}\n",
		"sort/sort.go":              "package sort\n\nfunc Mine() {}\n",
		"gen/gen.go":                "package gen\n\nfunc Map[T any](v T) T { return v }\n",
		"win/win_windows.go":        "package win\n\nfunc Only() {}\n",
		"cycle/cycle.go":            "package cycle\n\nimport _ \"example.com/a\"\n\nfunc Back() {}\n",
		"nested/go.mod":             "module example.com/nested\n\ngo 1.22\n",
		"nested/lib/lib.go":         "package lib\n\nfunc F() {}\n",
		"nested/internal/x/x.go":    "package x\n\nfunc F() {}\n",
		"internal/hid/hid.go":       "package hid\n\nfunc F() {}\n",
		"one/same/same.go":          "package same\n\nfunc F() {}\n\nfunc One() {}\n",
		"two/same/same.go":          "package same\n\nfunc F() {}\n",
		"testdata/td/td.go":         "package td\n\nfunc F() {}\n",
		"cmd/tool/main.go":          "package main\n\nfunc F() {}\n\nfunc main() {}\n",
		"tagged/tagged.go":          "//go:build special\n\npackage tagged\n\nfunc F() {}\n",
		"b_test.go":                 "package a_test\n",
		"helpers/helpers.go":        "package helpers\n",
		"helpers/helpers_test.go":   "package helpers\n\nfunc OnlyInTests() {}\n",
		"sibling/unsaved/unused.go": "package unsaved\n",
	})

	c := connect(t)
	c.start(t, root)

	open(t, c, filepath.Join(root, "sibling", "unsaved", "unused.go"), "package unsaved\n\nfunc Typed() {}\n")

	version := 0

	for name, tt := range map[string]struct {
		file, text, want string // want is text when empty
	}{
		"adds to a file without imports": {
			text: "package a\n\nfunc f() { fmt.Println() }\n",
			want: "package a\n\nimport \"fmt\"\n\nfunc f() { fmt.Println() }\n",
		},
		"adds several and groups them": {
			text: "package a\n\nimport \"os\"\n\nfunc f() { fmt.Println(os.Args); gen.Map(1) }\n",
			want: "package a\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\n\t\"example.com/a/gen\"\n)\n\nfunc f() { fmt.Println(os.Args); gen.Map(1) }\n",
		},
		"adds to an empty block": {
			text: "package a\n\nimport (\n)\n\nfunc f() { fmt.Println() }\n",
			want: "package a\n\nimport (\n\t\"fmt\"\n)\n\nfunc f() { fmt.Println() }\n",
		},
		"removes the second of a line": {
			text: "package a\n\nimport \"fmt\"; import \"os\"\n\nfunc f() { fmt.Println() }\n",
			want: "package a\n\nimport \"fmt\"\n\nfunc f() { fmt.Println() }\n",
		},
		"removes the first of a line": {
			text: "package a\n\nimport \"os\"; import \"fmt\"\n\nfunc f() { fmt.Println() }\n",
			want: "package a\n\nimport \"fmt\"\n\nfunc f() { fmt.Println() }\n",
		},
		"removes both of a line": {
			text: "package a\n\nimport \"os\"; import \"fmt\" // gone\n\nfunc f() {}\n",
			want: "package a\n\n\n\nfunc f() {}\n",
		},
		"removes one on the line of the package": {
			text: "package a; import \"os\"\n\nfunc f() {}\n",
			want: "package a\n\nfunc f() {}\n",
		},
		"removes one before other code": {
			text: "package a\n\nimport \"os\"; func f() {}\n",
			want: "package a\n\nfunc f() {}\n",
		},
		"removes the second of a line, not formatted": {
			text: "package a\n\nimport \"fmt\"; import \"os\"\n\nvar  x = fmt.Sprint\n",
			want: "package a\n\nimport \"fmt\"\n\nvar  x = fmt.Sprint\n",
		},
		"removes one of a line in a block": {
			text: "package a\n\nimport (\n\t\"os\"; \"fmt\"\n)\n\nfunc f() { fmt.Println() }\n",
			want: "package a\n\nimport (\"fmt\"\n)\n\nfunc f() { fmt.Println() }\n",
		},
		"removes the last one": {
			text: "package a\n\nimport \"os\" // gone\n\nfunc f() {}\n",
			want: "package a\n\nfunc f() {}\n",
		},
		"removes and adds in one block": {
			text: "package a\n\nimport (\n\t\"os\"\n)\n\nfunc f() { fmt.Println() }\n",
			want: "package a\n\nimport (\n\t\"fmt\"\n)\n\nfunc f() { fmt.Println() }\n",
		},
		"a local of the name is no use of the import": {
			text: "package a\n\nimport \"os\"\n\nfunc f() { var os struct{ A int }; _ = os.A }\n",
			want: "package a\n\nfunc f() { var os struct{ A int }; _ = os.A }\n",
		},
		"the workspace before the standard library": {
			text: "package a\n\nfunc f() { strings.Own() }\n",
			want: "package a\n\nimport \"example.com/a/strings\"\n\nfunc f() { strings.Own() }\n",
		},
		"the standard library when the workspace lacks a name": {
			text: "package a\n\nfunc f() { strings.Repeat(\"\", 1) }\n",
			want: "package a\n\nimport \"strings\"\n\nfunc f() { strings.Repeat(\"\", 1) }\n",
		},
		"a requirement, named as its path does not say": {
			text: "package a\n\nfunc f() { shape.Volume() }\n",
			want: "package a\n\nimport \"example.com/Dep/go-shape\"\n\nfunc f() { shape.Volume() }\n",
		},
		"a direct requirement before an indirect one": {
			text: "package a\n\nfunc f() { shape.Area() }\n",
			want: "package a\n\nimport \"example.com/Dep/go-shape\"\n\nfunc f() { shape.Area() }\n",
		},
		"generic types": {
			text: "package a\n\nvar _ generic.List[int]\n",
			want: "package a\n\nimport \"example.com/other/generic\"\n\nvar _ generic.List[int]\n",
		},
		"two of one rank":  {text: "package a\n\nfunc f() { same.F() }\n"},
		"two requirements": {text: "package a\n\nfunc f() { twice.F() }\n"},
		"one of them has it": {
			text: "package a\n\nfunc f() { same.One() }\n",
			want: "package a\n\nimport \"example.com/a/one/same\"\n\nfunc f() { same.One() }\n",
		},
		"not required":             {text: "package a\n\nfunc f() { nowhere.F() }\n"},
		"not built":                {text: "package a\n\nfunc f() { unbuilt.F(); tagged.F(); win.Only() }\n"},
		"another module's insides": {text: "package a\n\nfunc f() { in.Hidden(); x.F() }\n"},
		"a nested module":          {text: "package a\n\nfunc f() { lib.F() }\n"},
		"a command and testdata":   {text: "package a\n\nfunc f() { main.F(); td.F() }\n"},
		"a cycle":                  {text: "package a\n\nfunc f() { cycle.Back() }\n"},
		"declared in another file": {text: "package a\n\nfunc f() { _ = declared.F }\n"},
		"unsaved text of another file": {
			text: "package a\n\nfunc f() { unsaved.Typed() }\n",
			want: "package a\n\nimport \"example.com/a/sibling/unsaved\"\n\nfunc f() { unsaved.Typed() }\n",
		},
		"the module's own internal": {
			text: "package a\n\nfunc f() { hid.F() }\n",
			want: "package a\n\nimport \"example.com/a/internal/hid\"\n\nfunc f() { hid.F() }\n",
		},
		"from a nested module": {
			file: "nested/n.go",
			text: "package n\n\nfunc f() { lib.F(); x.F(); gen.Map(1) }\n",
			want: "package n\n\nimport (\n\t\"example.com/nested/internal/x\"\n\t\"example.com/nested/lib\"\n)\n\nfunc f() { lib.F(); x.F(); gen.Map(1) }\n",
		},
		"an external test imports what imports its package": {
			file: "b_test.go",
			text: "package a_test\n\nfunc f() { cycle.Back() }\n",
			want: "package a_test\n\nimport \"example.com/a/cycle\"\n\nfunc f() { cycle.Back() }\n",
		},
		"what a test declares is not exported": {text: "package a\n\nfunc f() { helpers.OnlyInTests() }\n"},
		"a syntax error":                       {text: "package a\n\nimport \"os\"\n\nfunc f() { fmt.Println( }\n"},
		"packages that do not load": {
			text: "package a\n\nimport (\n\tb \"example.com/absent/b\"\n\t\"example.com/unrequired/nowhere\"\n\n\t\"example.com/a/gone\"\n)\n",
		},
		"blank, dot and cgo stay": {
			text: "package a\n\n/*\n#include <stdio.h>\n*/\nimport \"C\"\n\nimport (\n\t. \"math\"\n\t_ \"os\"\n)\n\nfunc f() { C.puts(nil) }\n",
		},
		"used only for another system": {
			file: "c_windows.go",
			text: "//go:build windows\n\npackage a\n\nimport \"os\"\n\nfunc f() { _ = os.Args; win.Only() }\n",
			want: "//go:build windows\n\npackage a\n\nimport (\n\t\"os\"\n\n\t\"example.com/a/win\"\n)\n\nfunc f() { _ = os.Args; win.Only() }\n",
		},
		"after an emoji, in a formatted file": {
			text: "package a\n\nimport \"os\"\n\nvar s = \"\U0001F600\" + strconv.Itoa(1) // \U0001F600\n",
			want: "package a\n\nimport \"strconv\"\n\nvar s = \"\U0001F600\" + strconv.Itoa(1) // \U0001F600\n",
		},
		"after a comment of several lines": {
			text: "package a /* one\ntwo */ // three\n\nfunc f() { fmt.Println() }\n",
			want: "package a /* one\ntwo */ // three\n\nimport \"fmt\"\n\nfunc f() { fmt.Println() }\n",
		},
		"no place on a line with a declaration": {text: "package a; func f() { fmt.Println() }\n"},
		"the random bytes of cryptography": {
			text: "package a\n\nfunc f(b []byte) { rand.Read(b) }\n",
			want: "package a\n\nimport \"crypto/rand\"\n\nfunc f(b []byte) { rand.Read(b) }\n",
		},
		"generated": {text: "// Code generated by x. DO NOT EDIT.\n\npackage a\n\nimport \"os\"\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if tt.file == "" {
				tt.file = "a.go"
			}

			if tt.want == "" {
				tt.want = tt.text
			}

			path := filepath.Join(root, filepath.FromSlash(tt.file))
			version++

			c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
				"textDocument": map[string]any{"uri": uriOf(path), "languageId": "go", "version": version, "text": tt.text},
			}})

			if got := organizedText(t, c, path, tt.text); got != tt.want {
				t.Errorf("got %q\nwant %q", got, tt.want)
			}

			c.send(t, map[string]any{"method": "textDocument/didClose", "params": map[string]any{"textDocument": map[string]any{"uri": uriOf(path)}}})
		})
	}
}

func TestServe_OrganizeImportsUsesTheModulesOfGoWork(t *testing.T) {
	t.Setenv("GOWORK", "")

	root := writeTree(t, map[string]string{
		"go.work":    "go 1.22\n\nuse (\n\t./a\n\t./b\n)\n",
		"a/go.mod":   "module example.com/a\n\ngo 1.22\n",
		"a/a.go":     "package a\n",
		"b/go.mod":   "module example.com/b\n\ngo 1.22\n",
		"b/lib/l.go": "package lib\n\nfunc F() {}\n",
	})
	path := filepath.Join(root, "a", "a.go")
	text := "package a\n\nfunc f() { lib.F() }\n"

	// Only the module of the file is a folder of the client.
	c := connect(t)
	c.start(t, filepath.Join(root, "a"))
	open(t, c, path, text)

	want := "package a\n\nimport \"example.com/b/lib\"\n\nfunc f() { lib.F() }\n"
	if got := organizedText(t, c, path, text); got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestServe_OrganizeImportsFollowsWhatOtherFilesImport(t *testing.T) {
	modcache := writeTree(t, map[string]string{
		"example.com/google@v1.0.0/uuid/uuid.go":  "package uuid\n\nfunc New() {}\n",
		"example.com/other@v1.0.0/uuid/uuid.go":   "package uuid\n\nfunc New() {}\n\nfunc Other() {}\n",
		"example.com/below@v1.0.0/shape/shape.go": "package shape\n\nfunc Area() {}\n",
		"example.com/below@v1.0.0/slug/slug.go":   "package slug\n\nfunc Make() {}\n",
	})
	t.Setenv("GOMODCACHE", modcache)
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOWORK", "")

	root := writeTree(t, map[string]string{
		"go.mod": "module example.com/a\n\ngo 1.27\n\nrequire (\n\texample.com/google v1.0.0\n\texample.com/other v1.0.0\n" +
			"\texample.com/absent v1.0.0\n\texample.com/below v1.0.0 // indirect\n)\n",
		"types/types.go":   "package types\n\ntype Info struct{}\n\ntype Own struct{}\n",
		"std/a.go":         "package std\n",
		"std/b_windows.go": "package std\n\nimport \"go/types\"\n\nvar _ types.Info\n",
		"ids/a.go":         "package ids\n",
		"ids/b_test.go":    "package ids_test\n\nimport \"example.com/google/uuid\"\n\nvar _ = uuid.New\n",
		"mine/a.go":        "package mine\n",
		"mine/b.go":        "package mine\n\nimport \"example.com/a/types\"\n\nvar _ types.Info\n",
		"both/a.go":        "package both\n",
		"both/b.go":        "package both\n\nimport \"example.com/a/types\"\n\nvar _ types.Info\n",
		"both/c.go":        "package both\n\nimport \"go/types\"\n\nvar _ types.Info\n",
		"none/a.go":        "package none\n",
		"dice/a.go":        "package dice\n",
		"dice/b.go":        "package dice\n\nimport \"math/rand\"\n\nvar _ = rand.Int()\n",
	})

	c := connect(t)
	c.start(t, root)

	for name, tt := range map[string]struct {
		file, text, spec string // no spec means nothing is added
	}{
		"the standard library over the workspace":    {"std/a.go", "package std\n\nvar _ types.Info\n", `"go/types"`},
		"the workspace over the standard library":    {"mine/a.go", "package mine\n\nvar _ types.Info\n", `"example.com/a/types"`},
		"a requirement over the standard library":    {"ids/a.go", "package ids\n\nvar _ = uuid.New\n", `"example.com/google/uuid"`},
		"the module when the package says nothing":   {"none/a.go", "package none\n\nvar _ = uuid.New\n", `"example.com/google/uuid"`},
		"what is imported lacks a name":              {"ids/a.go", "package ids\n\nvar _ = uuid.Other\n", `"example.com/other/uuid"`},
		"random bytes beside a file that rolls dice": {"dice/a.go", "package dice\n\nvar _, _ = rand.Read(nil)\n", `"crypto/rand"`},
		"dice beside a file that rolls dice":         {"dice/a.go", "package dice\n\nvar _ = rand.Int()\n", `"math/rand"`},
		"the package imports both":                   {"both/a.go", "package both\n\nvar _ types.Info\n", ""},
		"the module imports both":                    {"none/a.go", "package none\n\nvar _ types.Info\n", ""},
		"only one of those imported has the name":    {"none/a.go", "package none\n\nvar _ types.Own\n", `"example.com/a/types"`},
		"a requirement not downloaded ranks higher":  {"none/a.go", "package none\n\nvar _ = slug.Make\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(root, filepath.FromSlash(tt.file))
			open(t, c, path, tt.text)

			want := tt.text
			if tt.spec != "" {
				clause, rest, _ := strings.Cut(tt.text, "\n")
				want = clause + "\n\nimport " + tt.spec + "\n" + rest
			}

			if got := organizedText(t, c, path, tt.text); got != want {
				t.Errorf("got %q\nwant %q", got, want)
			}

			c.send(t, map[string]any{"method": "textDocument/didClose", "params": map[string]any{"textDocument": map[string]any{"uri": uriOf(path)}}})
		})
	}
}

func TestServe_OrganizeImportsReadsTheVersionThatGoWorkSelects(t *testing.T) {
	modcache := writeTree(t, map[string]string{
		"example.com/dep@v1.1.0/go.mod":   "module example.com/dep\n\ngo 1.22\n",
		"example.com/dep@v1.1.0/pkg/p.go": "package pkg\n\nfunc F() {}\n",
	})
	t.Setenv("GOMODCACHE", modcache)
	t.Setenv("GOWORK", "")

	root := writeTree(t, map[string]string{
		"go.work":  "go 1.22\n\nuse (\n\t./a\n\t./b\n)\n",
		"a/go.mod": "module example.com/a\n\ngo 1.22\n\nrequire example.com/dep v1.0.0\n",
		"a/a.go":   "package a\n",
		"b/go.mod": "module example.com/b\n\ngo 1.22\n\nrequire example.com/dep v1.1.0\n",
		"b/b.go":   "package b\n",
	})
	path := filepath.Join(root, "a", "a.go")
	text := "package a\n\nfunc f() { pkg.F() }\n"

	c := connect(t)
	c.start(t, root)
	open(t, c, path, text)

	want := "package a\n\nimport \"example.com/dep/pkg\"\n\nfunc f() { pkg.F() }\n"
	if got := organizedText(t, c, path, text); got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestServe_OrganizeImportsAddsWhatOnlyAnotherModuleRequires(t *testing.T) {
	modcache := writeTree(t, map[string]string{
		"example.com/dep@v1.0.0/go.mod":   "module example.com/dep\n\ngo 1.22\n",
		"example.com/dep@v1.0.0/pkg/p.go": "package pkg\n\nfunc F() {}\n",
	})
	t.Setenv("GOMODCACHE", modcache)
	t.Setenv("GOWORK", "")

	root := writeTree(t, map[string]string{
		"go.work":  "go 1.22\n\nuse (\n\t./a\n\t./b\n)\n",
		"a/go.mod": "module example.com/a\n\ngo 1.22\n",
		"a/a.go":   "package a\n",
		"a/x.go":   "package a\n",
		"b/go.mod": "module example.com/b\n\ngo 1.22\n\nrequire example.com/dep v1.0.0\n",
		"b/b.go":   "package b\n",
	})
	path := filepath.Join(root, "a", "a.go")
	text := "package a\n\nfunc f() { pkg.F() }\n"

	c := connect(t)
	c.start(t, root)
	open(t, c, path, text)

	// Nothing of the module imports it: taking it would need a change of go.mod.
	if got := organizedText(t, c, path, text); got != text {
		t.Errorf("without a file that imports it: got %q", got)
	}

	open(t, c, filepath.Join(root, "a", "x.go"), "package a\n\nimport \"example.com/dep/pkg\"\n\nvar _ = pkg.F\n")

	want := "package a\n\nimport \"example.com/dep/pkg\"\n\nfunc f() { pkg.F() }\n"
	if got := organizedText(t, c, path, text); got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestServe_OrganizeImportsReadsWhatIsVendored(t *testing.T) {
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Setenv("GOWORK", "")

	root := writeTree(t, map[string]string{
		"go.mod":                          "module example.com/a\n\ngo 1.22\n\nrequire example.com/dep v1.0.0\n",
		"a.go":                            "package a\n",
		"vendor/modules.txt":              "# example.com/dep v1.0.0\n## explicit; go 1.22\nexample.com/dep/pkg\n",
		"vendor/example.com/dep/pkg/p.go": "package pkg\n\nfunc F() {}\n",
	})
	path := filepath.Join(root, "a.go")
	text := "package a\n\nfunc f() { pkg.F() }\n"

	c := connect(t)
	c.start(t, root)
	open(t, c, path, text)

	want := "package a\n\nimport \"example.com/dep/pkg\"\n\nfunc f() { pkg.F() }\n"
	if got := organizedText(t, c, path, text); got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestServe_OrganizeImportsKeepsWindowsLineEnds(t *testing.T) {
	t.Setenv("GOWORK", "")

	root := writeTree(t, map[string]string{
		"go.mod":     "module example.com/a\n\ngo 1.22\n",
		"a.go":       "package a\n",
		"gen/gen.go": "package gen\n\nfunc F() {}\n",
	})
	path := filepath.Join(root, "a.go")
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	text := crlf("package a\n\nimport \"os\"\n\nfunc f() { fmt.Println(os.Args); gen.F() }\n")

	c := connect(t)
	c.start(t, root)
	open(t, c, path, text)

	want := crlf("package a\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\n\t\"example.com/a/gen\"\n)\n\nfunc f() { fmt.Println(os.Args); gen.F() }\n")
	if got := organizedText(t, c, path, text); got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}

	// The import a completion brings ends its lines the same way.
	r := c.ask(t, "textDocument/completion", map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)}, "position": position{Line: 4, Character: len("func f() { fmt.Println(os.Args); gen.F")},
	})

	var list completed

	err := json.Unmarshal(r.Result, &list)
	if err != nil {
		t.Fatal(err)
	}

	if len(list.Items) == 0 || len(list.Items[0].Additional) != 1 || list.Items[0].Additional[0].NewText != crlf("\nimport \"example.com/a/gen\"") {
		t.Errorf("got %s, want an import with CRLF", r.Result)
	}
}

func TestServe_OrganizeImportsNamesTheVersionItEdits(t *testing.T) {
	root, path := writeModule(t, "package a\n")
	c := connect(t)

	r := c.ask(t, "initialize", map[string]any{
		"rootUri":      uriOf(root),
		"capabilities": map[string]any{"workspace": map[string]any{"workspaceEdit": map[string]any{"documentChanges": true}}},
	})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	open(t, c, path, "package a\n\nimport \"os\"\n")

	r = c.ask(t, "textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
		"range":        span{},
		"context":      map[string]any{"diagnostics": []any{}, "only": []string{organizeImports}},
	})

	var actions []codeAction

	err := json.Unmarshal(r.Result, &actions)
	if err != nil {
		t.Fatal(err)
	}

	if len(actions) != 1 || len(actions[0].Edit.DocumentChanges) != 1 || actions[0].Edit.Changes != nil {
		t.Fatalf("got %s, want one edit of a document", r.Result)
	}

	version := actions[0].Edit.DocumentChanges[0].TextDocument.Version
	if version == nil || *version != 1 {
		t.Errorf("got %s, want version 1", r.Result)
	}
}

func TestServe_RangeFormattingChangesOnlyTheLinesSelected(t *testing.T) {
	text := "package a\n\nvar  x=1\nvar  y=2\n\n// \U0001F600\nfunc f[T any]( v T ) {}\n"

	for name, tt := range map[string]struct {
		text       string
		start, end position
		want       string
	}{
		"one line of two": {text, position{3, 0}, position{3, 5}, "package a\n\nvar  x=1\nvar y = 2\n\n// \U0001F600\nfunc f[T any]( v T ) {}\n"},
		"up to the start of a line": {
			text, position{2, 0}, position{3, 0}, "package a\n\nvar x = 1\nvar  y=2\n\n// \U0001F600\nfunc f[T any]( v T ) {}\n",
		},
		"generic function": {text, position{6, 3}, position{6, 3}, "package a\n\nvar  x=1\nvar  y=2\n\n// \U0001F600\nfunc f[T any](v T) {}\n"},
		"imports that move": {
			"package a\n\nimport (\n\t\"os\"\n\t\"fmt\"\n)\n", position{3, 0}, position{3, 2},
			"package a\n\nimport (\n\t\"os\"\n\t\"fmt\"\n)\n",
		},
		"windows newlines": {
			"package a\r\n\r\nvar  x=1\r\nvar  y=2\r\n", position{3, 0}, position{3, 5}, "package a\r\n\r\nvar  x=1\r\nvar y = 2\r\n",
		},
		"syntax error": {"package a\n\nvar  x=(\n", position{2, 0}, position{2, 3}, "package a\n\nvar  x=(\n"},
	} {
		t.Run(name, func(t *testing.T) {
			root, _ := writeModule(t, "package a\n")
			path := filepath.Join(root, "a_test.go")

			c := connect(t)
			c.start(t, root)
			open(t, c, path, tt.text)

			r := c.ask(t, "textDocument/rangeFormatting", map[string]any{
				"textDocument": map[string]any{"uri": uriOf(path)},
				"range":        span{Start: tt.start, End: tt.end},
			})
			if r.Error != nil {
				t.Fatal(r.Error)
			}

			var edits []textEdit

			err := json.Unmarshal(r.Result, &edits)
			if err != nil {
				t.Fatal(err)
			}

			if got := edited(t, utf16Encoding, tt.text, edits); got != tt.want {
				t.Errorf("got %q\nwant %q", got, tt.want)
			}
		})
	}
}
