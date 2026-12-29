package lsp

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// moving starts a client that does the file operations named on a module of
// files, and returns where the package clause of name is.
func moving(t *testing.T, files map[string]string, name string, operations ...string) (c *client, root string, texts map[string]string, where map[string]any) {
	t.Helper()

	texts = maps.Clone(files)
	if _, ok := texts["go.mod"]; !ok && texts["go.work"] == "" {
		texts["go.mod"] = "module example.com/a\n\ngo 1.24\n"
	}

	root = writeFiles(t, texts)
	c = operatingClient(t, root, operations...)

	return c, root, texts, cursor(t, filepath.Join(root, name), texts[name], "\npackage ")
}

// movedTo moves the package at where to folder and returns the files after it,
// the moves made, and fails the test when they no longer compile.
func movedTo(t *testing.T, c *client, root string, texts map[string]string, where map[string]any, folder string) (map[string]string, []string) {
	t.Helper()

	edit := result[workspaceEdit](t, renameAt(t, c, where, folder))
	changed, operations := operated(t, &edit, root, texts)

	all := maps.Clone(changed)
	if _, ok := all["go.mod"]; !ok && all["go.work"] == "" {
		t.Fatal("go.mod is gone")
	}

	if out := compileError(t, all); out != "" {
		t.Errorf("the moved code does not compile:\n%s", out)
	}

	slices.Sort(operations)

	return changed, operations
}

func packageTexts() map[string]string {
	return map[string]string{
		"x/x.go":           "\n// Package x is.\npackage x\n\nimport _ \"embed\"\n\n//go:embed data.txt\nvar Data string\n\n// F is f.\nfunc F() int { return 1 }\n",
		"x/data.txt":       "data\n",
		"x/testdata/d.txt": "d\n",
		"x/x_test.go":      "\npackage x\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { F() }\n",
		"x/ext_test.go":    "\npackage x_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/a/x\"\n)\n\nfunc TestExt(t *testing.T) { x.F() }\n",
		"x/x_plan9.go":     "\npackage x\n\nvar onPlan9 = F\n",
		"x/sub/sub.go":     "package sub\n\nimport \"example.com/a/x\"\n\nvar _ = x.F\n",
		"use.go":           "package a\n\nimport (\n\t\"example.com/a/x\"\n\t\"example.com/a/x/sub\"\n)\n\nvar _ = x.F\n\nvar _ = sub.S\n",
		"x/sub/s.go":       "package sub\n\nconst S = 1\n",
		"alias.go":         "package a\n\nimport other \"example.com/a/x\"\n\nvar _ = other.Data\n",
	}
}

func TestServe_RenameOfAPackageClauseToAFolderMovesThePackage(t *testing.T) {
	c, root, texts, where := moving(t, packageTexts(), "x/x.go", "create", "rename", "delete")

	changed, operations := movedTo(t, c, root, texts, where, "lib/y")

	want := []string{
		"rename x/data.txt lib/y/data.txt",
		"rename x/ext_test.go lib/y/ext_test.go",
		"rename x/testdata/d.txt lib/y/testdata/d.txt",
		"rename x/x.go lib/y/x.go",
		"rename x/x_plan9.go lib/y/x_plan9.go",
		"rename x/x_test.go lib/y/x_test.go",
	}
	if !slices.Equal(operations, want) {
		t.Errorf("got %q, want %q", operations, want)
	}

	for name, part := range map[string]string{
		"lib/y/x.go":        "// Package x is.\npackage y\n",
		"lib/y/ext_test.go": "package y_test\n",
		"lib/y/x_plan9.go":  "package y\n",
		"x/sub/sub.go":      "\"example.com/a/lib/y\"\n\nvar _ = y.F",
		"use.go":            "var _ = y.F",
		"alias.go":          "import other \"example.com/a/lib/y\"",
	} {
		if !strings.Contains(changed[name], part) {
			t.Errorf("no %q in %s:\n%q", part, name, changed[name])
		}
	}
}

func TestServe_APackageMoveIsSentAsRenamesBeforeTheEdits(t *testing.T) {
	c, root, _, where := moving(t, map[string]string{"x/x.go": "\npackage x\n"}, "x/x.go", "rename")

	r := renameAt(t, c, where, "y/")
	want := fmt.Sprintf(`{"documentChanges":[{"kind":"rename","oldUri":%q,"newUri":%q},{"textDocument":{"uri":%q,"version":null},`,
		uriOf(filepath.Join(root, "x/x.go")), uriOf(filepath.Join(root, "y/x.go")), uriOf(filepath.Join(root, "y/x.go")))

	if !strings.HasPrefix(string(r.Result), want) {
		t.Errorf("got %s %v, want it to start %s", r.Result, r.Error, want)
	}
}

func TestServe_APackageMoveKeepsANameThatWasNotTheFolders(t *testing.T) {
	for _, folder := range []string{"go-z", "v2"} {
		t.Run(folder, func(t *testing.T) {
			c, root, texts, where := moving(t, map[string]string{
				folder + "/x.go": "\npackage x\n\nfunc F() {}\n",
				"use.go":         "package a\n\nimport \"example.com/a/" + folder + "\"\n\nvar _ = x.F\n",
			}, folder+"/x.go", "rename")

			changed, _ := movedTo(t, c, root, texts, where, "lib/z")
			if changed["lib/z/x.go"] != texts[folder+"/x.go"] {
				t.Errorf("got %q", changed["lib/z/x.go"])
			}
		})
	}
}

func TestServe_APackageMoveTakesTheUnsavedText(t *testing.T) {
	c, root, texts, where := moving(t, map[string]string{"x/x.go": "\npackage x\n"}, "x/x.go", "rename")
	texts["x/x.go"] = "\npackage x\n\nfunc Unsaved() {}\n"
	c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(filepath.Join(root, "x/x.go")), "languageId": "go", "version": 3, "text": texts["x/x.go"]},
	}})

	r := renameAt(t, c, where, "lib/y")
	edit := result[workspaceEdit](t, r)
	changed, _ := operated(t, &edit, root, texts)

	if changed["lib/y/x.go"] != "\npackage y\n\nfunc Unsaved() {}\n" || !strings.Contains(string(r.Result), `"version":3`) {
		t.Errorf("got %q from %s", changed["lib/y/x.go"], r.Result)
	}
}

func TestServe_APackageMoveRewritesLinkedModules(t *testing.T) {
	c, root, texts, where := moving(t, map[string]string{
		"go.work":    goWork,
		"lib/go.mod": "module example.com/lib\n\ngo 1.24\n",
		"lib/s/s.go": "\npackage s\n\nfunc F() {}\n",
		"app/go.mod": "module example.com/app\n\ngo 1.24\n\nrequire example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n",
		"app/app.go": "package app\n\nimport \"example.com/lib/s\"\n\nvar _ = s.F\n",
	}, "lib/s/s.go", "rename")

	edit := result[workspaceEdit](t, renameAt(t, c, where, "pkg/t"))
	changed, _ := operated(t, &edit, root, texts)

	if !strings.Contains(changed["app/app.go"], "\"example.com/lib/pkg/t\"\n\nvar _ = t.F") || changed["lib/pkg/t/s.go"] == "" {
		t.Errorf("got %q", changed)
	}
}

func TestServe_APackageMoveIsRefused(t *testing.T) {
	plain := map[string]string{"x/x.go": "\npackage x\n\nfunc F() {}\n", "use.go": "package a\n\nimport \"example.com/a/x\"\n\nvar _ = x.F\n"}
	with := func(more map[string]string) map[string]string {
		out := maps.Clone(plain)
		maps.Copy(out, more)

		return out
	}

	for _, tc := range []struct {
		name, folder, want string
		files              map[string]string
	}{
		{"out of the module", "../y", "not a folder of the module", plain},
		{"an absolute folder", "/y", "not a folder of the module", plain},
		{"the module's own folder", "./", "not a folder of the module", plain},
		{"its own folder", "x/", "already", plain},
		{"a folder go leaves out", "testdata/y", "testdata", plain},
		{"a folder with Go files", "z/", "already has Go files", with(map[string]string{"z/z.go": "package z\n"})},
		{"a folder with external tests only", "z/", "already has Go files", with(map[string]string{"z/z_test.go": "package z_test\n"})},
		{"a nested module", "n/y", "another module", with(map[string]string{"n/go.mod": "module example.com/n\n\ngo 1.24\n"})},
		{"a file that is in the way", "z/", "already exists", with(map[string]string{"x/n.txt": "", "z/n.txt": ""})},
		{"a folder within it that exists", "x/d", "inside", with(map[string]string{"x/d/n.txt": ""})},
		{"a package named main", "main/", "main", plain},
		{"a package named init", "y/init", "not renamed to init", plain},
		{"an internal folder an importer cannot see", "z/internal/y", "cannot import", plain},
		{
			"an internal import the package can no longer make", "y/", "cannot import",
			map[string]string{
				"q/x/x.go":          "\npackage x\n\nimport \"example.com/a/q/internal/i\"\n\nvar _ = i.I\n",
				"q/internal/i/i.go": "package i\n\nconst I = 1\n",
			},
		},
		{"assembly", "y/", "x_amd64.s", with(map[string]string{"x/x_amd64.s": ""})},
		{"C source", "y/", "x.h", with(map[string]string{"x/x.h": ""})},
		{"cgo", "y/", `imports "C"`, with(map[string]string{"x/c.go": "//go:build never\n\npackage x\n\nimport \"C\"\n"})},
		{"a file of the folder that does not parse", "y/", "does not parse", with(map[string]string{"x/b.go": "package x\n\nfunc (\n"})},
		{"an importer that does not parse", "y/", "syntax error", with(map[string]string{"b/b.go": "package b\n\nimport \"example.com/a/x\"\n\nfunc (\n"})},
		{"a raw import", "y/", "would still import", with(map[string]string{"b.go": "package a\n\nimport r `example.com/a/x`\n\nvar _ = r.F\n"})},
		{
			"a linkname to it", "y/", "go:linkname",
			with(map[string]string{"b.go": "package a\n\nimport _ \"unsafe\"\n\n//go:linkname f example.com/a/x.F\nfunc f()\n"}),
		},
		{
			"files a parent embeds", "y/", "embed",
			with(map[string]string{"e.go": "package a\n\nimport \"embed\"\n\n//go:embed x\nvar files embed.FS\n"}),
		},
		{
			"files of a package below that it embeds", "y/", "embed",
			with(map[string]string{"x/e.go": "package x\n\nimport \"embed\"\n\n//go:embed all:sub\nvar files embed.FS\n", "x/sub/s.go": "package sub\n"}),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _, where := moving(t, tc.files, sourceOf(tc.files), "create", "rename", "delete")
			refusal(t, renameAt(t, c, where, tc.folder), tc.want)
		})
	}

	t.Run("the module's root package", func(t *testing.T) {
		c, _, _, where := moving(t, map[string]string{"a.go": "\npackage a\n"}, "a.go", "rename")
		refusal(t, renameAt(t, c, where, "y/"), "go.mod")
	})

	t.Run("a link among the files", func(t *testing.T) {
		c, root, _, where := moving(t, with(map[string]string{"t.txt": ""}), "x/x.go", "rename")

		err := os.Symlink("../t.txt", filepath.Join(root, "x", "l.go"))
		if err != nil {
			t.Fatal(err)
		}

		refusal(t, renameAt(t, c, where, "y/"), "l.go")
	})

	t.Run("a client that cannot rename files", func(t *testing.T) {
		c, _, _, where := moving(t, plain, "x/x.go", "create", "delete")
		refusal(t, renameAt(t, c, where, "y/"), "cannot rename files")
	})

	t.Run("an open file that is not saved yet", func(t *testing.T) {
		c, root, _, where := moving(t, plain, "x/x.go", "rename")
		c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
			"textDocument": map[string]any{"uri": uriOf(filepath.Join(root, "x/new.go")), "languageId": "go", "version": 1, "text": "package x\n"},
		}})
		refusal(t, renameAt(t, c, where, "y/"), "save")
	})

	t.Run("a file that the disk has and nothing told of", func(t *testing.T) {
		c, root, _, where := moving(t, plain, "x/x.go", "rename")
		result[workspaceEdit](t, renameAt(t, c, where, "y/"))

		err := os.WriteFile(filepath.Join(root, "x", "late.go"), []byte("package x\n"), 0o600)
		if err != nil {
			t.Fatal(err)
		}

		r := renameAt(t, c, where, "y/")

		// The first answer may only say that the text changed.
		if r.Error != nil && r.Error.Code == codeContentModified {
			r = renameAt(t, c, where, "y/")
		}

		var edit workspaceEdit

		if r.Error == nil {
			err = json.Unmarshal(r.Result, &edit)
			if err != nil || !strings.Contains(string(r.Result), "late.go") {
				t.Errorf("late.go is left behind: %s", r.Result)
			}
		}
	})

	t.Run("an import is not moved", func(t *testing.T) {
		c, root, texts, _ := moving(t, plain, "x/x.go", "rename")
		refusal(t, renameAt(t, c, cursor(t, filepath.Join(root, "use.go"), texts["use.go"], "import \"example.com/a/"), "y/z"), "identifier")
	})
}

// sourceOf is the file of files whose package is moved.
func sourceOf(files map[string]string) string {
	if _, ok := files["q/x/x.go"]; ok {
		return "q/x/x.go"
	}

	return "x/x.go"
}
