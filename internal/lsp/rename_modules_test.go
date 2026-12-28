package lsp

import (
	"path/filepath"
	"testing"
)

const (
	useLib = "require example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n"
	goWork = "go 1.24\n\nuse (\n\t./app\n\t./lib\n)\n"
)

// workTexts is a go.work of a library and an application, and a module it leaves out.
func workTexts() map[string]string {
	return map[string]string{
		"go.work":    goWork,
		"lib/go.mod": "module example.com/lib\n\ngo 1.24\n",
		"lib/lib.go": "package lib\n\ntype Store struct{ Name string }\n\nfunc (s *Store) Save() {}\n\n" +
			"type Saving interface{ Save() }\n\nfunc Open() *Store { return &Store{} }\n",
		"app/go.mod": "module example.com/app\n\ngo 1.24\n",
		"app/app.go": "package app\n\nimport \"example.com/lib\"\n\nvar _ = \"😀é\" + lib.Open().Name\n\n" +
			"func use(s lib.Saving) { lib.Open().Save(); s.Save() }\n",
		"app/app_test.go": "package app_test\n\nimport \"example.com/lib\"\n\nvar _ = lib.Open().Name\n",
		// A use through a value, in a package that does not import lib.
		"app/far/far.go":    "package far\n\nimport \"example.com/app/get\"\n\nfunc use() { get.Store().Save() }\n",
		"app/get/get.go":    "package get\n\nimport \"example.com/lib\"\n\nfunc Store() *lib.Store { return lib.Open() }\n",
		"app/impl/i.go":     "package impl\n\nimport \"example.com/lib\"\n\ntype File struct{}\n\nfunc (File) Save() {}\n\nvar _ lib.Saving = File{}\n",
		"other/go.mod":      "module example.com/other\n\ngo 1.24\n",
		"other/other.go":    "package other\n\ntype Store struct{}\n\nfunc (Store) Save() {}\n\nfunc Open() {}\n",
		"other/broken/b.go": "package broken\n\nfunc Open( {\n",
	}
}

func TestServe_RenameInEveryModuleOfAGoWork(t *testing.T) {
	texts := workTexts()

	for _, tc := range []struct {
		before, old, new string
		files            []string
	}{
		{"func Op", "Open", "Dial", []string{"lib/lib.go", "app/app.go", "app/app_test.go", "app/get/get.go"}},
		{"type Sto", "Store", "Shop", []string{"lib/lib.go", "app/get/get.go"}},
		{"struct{ Na", "Name", "Title", []string{"lib/lib.go", "app/app.go", "app/app_test.go"}},
		{"Store) Sa", "Save", "Put", []string{"lib/lib.go", "app/app.go", "app/far/far.go", "app/impl/i.go"}},
		{"interface{ Sa", "Save", "Put", []string{"lib/lib.go", "app/app.go", "app/far/far.go", "app/impl/i.go"}},
	} {
		t.Run(tc.before, func(t *testing.T) {
			root := writeFiles(t, texts)
			c := connect(t)
			c.start(t, root)

			path := filepath.Join(root, "lib", "lib.go")
			got := renamed(t, renameAt(t, c, cursor(t, path, texts["lib/lib.go"], tc.before), tc.new), root, texts)

			want := replaced(texts, tc.old, tc.new, tc.files...)
			// get.Store is a function of the application's own.
			if tc.old == "Store" {
				want["app/get/get.go"] = "package get\n\nimport \"example.com/lib\"\n\nfunc Store() *lib.Shop { return lib.Open() }\n"
			}

			wantTexts(t, got, want)
		})
	}
}

func TestServe_RenameFromTheUsingModuleRenamesInTheDeclaringOne(t *testing.T) {
	texts := workTexts()
	root := writeFiles(t, texts)
	c := connect(t)
	c.start(t, root)

	path := filepath.Join(root, "app", "app.go")
	got := renamed(t, renameAt(t, c, cursor(t, path, texts["app/app.go"], "\"😀é\" + lib.Op"), "Dial"), root, texts)
	wantTexts(t, got, replaced(texts, "Open", "Dial", "lib/lib.go", "app/app.go", "app/app_test.go", "app/get/get.go"))
}

func TestServe_RenameReachesAModuleOfTheGoWorkThatIsNotOpened(t *testing.T) {
	texts := workTexts()
	root := writeFiles(t, texts)
	c := connect(t)
	c.start(t, filepath.Join(root, "lib"))

	path := filepath.Join(root, "lib", "lib.go")
	got := renamed(t, renameAt(t, c, cursor(t, path, texts["lib/lib.go"], "func Op"), "Dial"), root, texts)
	wantTexts(t, got, replaced(texts, "Open", "Dial", "lib/lib.go", "app/app.go", "app/app_test.go", "app/get/get.go"))
}

func TestServe_RenameInAnotherWorkspaceFolderThatReplacesTheModule(t *testing.T) {
	texts := map[string]string{
		"lib/go.mod": "module example.com/lib\n\ngo 1.24\n",
		"lib/lib.go": "package lib\n\nfunc Old() {}\n",
		"app/go.mod": "module example.com/app\n\ngo 1.24\n\n" + useLib,
		"app/app.go": "package app\n\nimport \"example.com/lib\"\n\nvar _ = lib.Old\n",
	}
	root := writeFiles(t, texts)
	c := connect(t)
	c.initialize(t, map[string]any{"workspaceFolders": []map[string]any{
		{"uri": uriOf(filepath.Join(root, "lib")), "name": "lib"},
		{"uri": uriOf(filepath.Join(root, "app")), "name": "app"},
	}})

	path := filepath.Join(root, "lib", "lib.go")
	got := renamed(t, renameAt(t, c, cursor(t, path, texts["lib/lib.go"], "func "), "New"), root, texts)
	wantTexts(t, got, replaced(texts, "Old", "New", "lib/lib.go", "app/app.go"))
}

func TestServe_RenameRefusesWithAModuleThatCannotBeLoaded(t *testing.T) {
	for _, tc := range []struct {
		name, file, text, want string
	}{
		{"a go.work use without a module", "go.work", "go 1.24\n\nuse (\n\t./app\n\t./lib\n\t./gone\n)\n", "gone"},
		{"a go.mod that does not parse", "app/go.mod", "module example.com/app\n\nrequire (\n", "app"},
		{"a test file in an unopened module that does not check", "app/app_test.go",
			"package app_test\n\nimport \"example.com/lib\"\n\nfunc f() { lib.Open(); undefined() }\n", "app_test.go"},
		{"a syntax error in a module that uses it", "app/app_test.go",
			"package app_test\n\nimport \"example.com/lib\"\n\nfunc f( { lib.Open() }\n", "app_test.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			texts := workTexts()
			texts[tc.file] = tc.text
			root := writeFiles(t, texts)
			c := connect(t)
			c.start(t, filepath.Join(root, "lib"))

			path := filepath.Join(root, "lib", "lib.go")
			refusal(t, renameAt(t, c, cursor(t, path, texts["lib/lib.go"], "func Op"), "Dial"), tc.want)
		})
	}
}

func TestServe_RenameAcrossModulesFollowsUnsavedText(t *testing.T) {
	texts := map[string]string{
		"go.work": goWork, "lib/go.mod": "module example.com/lib\n\ngo 1.24\n", "app/go.mod": "module example.com/app\n\ngo 1.24\n",
		"lib/lib.go": "package lib\n\nfunc Old() {}\n", "app/app.go": "package app\n",
	}
	root := writeFiles(t, texts)
	c := connect(t)
	c.start(t, root)

	lib, app := filepath.Join(root, "lib", "lib.go"), filepath.Join(root, "app", "app.go")
	got := renamed(t, renameAt(t, c, cursor(t, lib, texts["lib/lib.go"], "func "), "New"), root, texts)
	wantTexts(t, got, replaced(texts, "Old", "New", "lib/lib.go"))

	texts["app/app.go"] = "package app\n\nimport \"example.com/lib\"\n\nvar _ = lib.Old\n"
	open(t, c, app, texts["app/app.go"])

	got = renamed(t, renameAt(t, c, cursor(t, lib, texts["lib/lib.go"], "func "), "New"), root, texts)
	wantTexts(t, got, replaced(texts, "Old", "New", "lib/lib.go", "app/app.go"))
}

// The clauses of the package and the qualified uses, in another module too.
func TestServe_RenameAPackageAcrossModules(t *testing.T) {
	texts := map[string]string{
		"go.work": goWork, "lib/go.mod": "module example.com/lib\n\ngo 1.24\n", "app/go.mod": "module example.com/app\n\ngo 1.24\n",
		"lib/store/s.go": "package store\n\nfunc Open() {}\n",
		"app/app.go":     "package app\n\nimport \"example.com/lib/store\"\n\nvar _ = store.Open\n",
	}
	root := writeFiles(t, texts)
	c := connect(t)
	c.start(t, root)

	path := filepath.Join(root, "lib", "store", "s.go")
	got := renamed(t, renameAt(t, c, cursor(t, path, texts["lib/store/s.go"], "package "), "shop"), root, texts)
	wantTexts(t, got, map[string]string{
		"lib/store/s.go": "package shop\n\nfunc Open() {}\n",
		"app/app.go":     "package app\n\nimport \"example.com/lib/store\"\n\nvar _ = shop.Open\n",
	})
}

// What the application writes, renamed or refused from the library.
func TestServe_RenameAcrossModulesOfWhatTheUserWrites(t *testing.T) {
	const lib = "package lib\n\ntype Store struct{}\n\nfunc (Store) Save() {}\n\nfunc Open() {}\n"

	for _, tc := range []struct{ name, app, before, want string }{
		{"an embedded type", "import \"example.com/lib\"\n\ntype A struct{ *lib.Store }\n\nvar _ = A{Store: nil}.Store\n", "type Sto", ""},
		{
			"a method through an unnamed interface",
			"import \"example.com/lib\"\n\nfunc f(x any) { x.(interface{ Save() }).Save() }\n\nfunc g() { f(lib.Store{}) }\n",
			"Store) Sa", "anonymous interface",
		},
		{"a name a dot import takes", "import . \"example.com/lib\"\n\nfunc Title() {}\n\nvar _ = Open\n", "func Op", "dot-imports"},
		{"a name a dot import shadows", "import . \"example.com/lib\"\n\nfunc f() {\n\tTitle := 1\n\t_ = Title\n\tOpen()\n}\n", "func Op", "Title"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			texts := map[string]string{
				"go.work": goWork, "lib/go.mod": "module example.com/lib\n\ngo 1.24\n", "app/go.mod": "module example.com/app\n\ngo 1.24\n",
				"lib/lib.go": lib, "app/app.go": "package app\n\n" + tc.app,
			}
			root := writeFiles(t, texts)
			c := connect(t)
			c.start(t, root)

			r := renameAt(t, c, cursor(t, filepath.Join(root, "lib", "lib.go"), lib, tc.before), "Title")
			if tc.want != "" {
				refusal(t, r, tc.want)
				return
			}

			wantTexts(t, renamed(t, r, root, texts), replaced(texts, "Store", "Title", "lib/lib.go", "app/app.go"))
		})
	}
}

func TestServe_RenameRefusesTwoLinkedModulesOfOnePath(t *testing.T) {
	texts := map[string]string{
		"lib/go.mod":  "module example.com/lib\n\ngo 1.24\n",
		"lib/lib.go":  "package lib\n\nfunc Old() {}\n",
		"fork/go.mod": "module example.com/lib\n\ngo 1.24\n",
		"fork/f.go":   "package lib\n",
		"app/go.mod":  "module example.com/app\n\ngo 1.24\n\n" + useLib + "\nreplace example.com/x => ../fork\n",
		"app/app.go":  "package app\n\nimport \"example.com/lib\"\n\nvar _ = lib.Old\n",
	}
	root := writeFiles(t, texts)
	c := connect(t)
	c.start(t, root)

	path := filepath.Join(root, "lib", "lib.go")
	refusal(t, renameAt(t, c, cursor(t, path, texts["lib/lib.go"], "func "), "New"), "example.com/lib too")
}

func TestServe_RenameOfAnUnnamedStructFieldInEveryModule(t *testing.T) {
	texts := map[string]string{
		"go.work": goWork, "lib/go.mod": "module example.com/lib\n\ngo 1.24\n", "app/go.mod": "module example.com/app\n\ngo 1.24\n",
		"lib/lib.go": "package lib\n\nvar Cases []struct{ Name int }\n",
		"app/app.go": "package app\n\nimport \"example.com/lib\"\n\nfunc f() {\n\tfor _, c := range lib.Cases {\n\t\t_ = c.Name\n\t}\n\tlib.Cases = []struct{ Name int }{{Name: 1}}\n}\n",
	}
	root := writeFiles(t, texts)
	c := connect(t)
	c.start(t, root)

	path := filepath.Join(root, "lib", "lib.go")
	got := renamed(t, renameAt(t, c, cursor(t, path, texts["lib/lib.go"], "struct{ Na"), "Title"), root, texts)
	wantTexts(t, got, replaced(texts, "Name", "Title", "lib/lib.go", "app/app.go"))
}
