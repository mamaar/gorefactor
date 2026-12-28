package navigation

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// edit hands the navigator unsaved text, which may hold a cursor.
func (p *project) edit(name, content string) {
	before, after, marked := strings.Cut(content, "‸")
	if marked {
		p.cursors[name] = len(before)
	}

	p.nav.Edit(filepath.Join(p.root, name), []byte(before+after))
}

// unnumbered drops the line numbers, which differ between Go releases.
func unnumbered(shown []string) []string {
	out := make([]string, len(shown))

	for i, s := range shown {
		parts := strings.Split(s, ":")
		out[i] = parts[0] + " " + parts[2]
	}

	return out
}

func TestEdit_UnsavedTextIsSearchedUntilTheFileIsClosed(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod": mod,
		"a/a.go": "package a\n\nfunc ‸F() {}\n",
		"b/b.go": "package b\n\nimport \"example.com/m/a\"\n\nvar _ = a.F\n",
	})
	saved := p.cursors["a/a.go"]
	expect(t, "references at first", p.references(t, "a/a.go"), "a/a.go:3:F", "b/b.go:5:F")

	p.edit("a/a.go", "package a\n\n// Moved down.\nfunc ‸F() {}\n")
	p.edit("b/new.go", "package b\n\nimport \"example.com/m/a\"\n\nvar _ = a.F\n")
	expect(t, "references after edits", p.references(t, "a/a.go"), "a/a.go:4:F", "b/b.go:5:F", "b/new.go:5:F")

	// Disk changes below an open file must not bring its saved text back.
	p.changed(t, "a/a.go", "b/new.go")
	expect(t, "references after a notice about the open files", p.references(t, "a/a.go"), "a/a.go:4:F", "b/b.go:5:F", "b/new.go:5:F")

	p.changed(t, "go.mod")
	expect(t, "references after a reload", p.references(t, "a/a.go"), "a/a.go:4:F", "b/b.go:5:F", "b/new.go:5:F")

	p.nav.Close(filepath.Join(p.root, "a/a.go"))
	p.nav.Close(filepath.Join(p.root, "b/new.go"))

	p.cursors["a/a.go"] = saved
	expect(t, "references after closing", p.references(t, "a/a.go"), "a/a.go:3:F", "b/b.go:5:F")
}

func TestEdit_UnsavedImportIsResolved(t *testing.T) {
	p := load(t, map[string]string{"go.mod": mod, "a/a.go": "package a\n\nimport \"errors\"\n\nvar _ = errors.‸New\n"})
	expect(t, "definition at first", unnumbered(p.definition(t, "a/a.go")), "errors/errors.go New")

	p.edit("a/a.go", "package a\n\nimport \"container/list\"\n\nvar _ = list.‸New\n")
	expect(t, "definition through a new import", unnumbered(p.definition(t, "a/a.go")), "container/list/list.go New")
}

func TestEdit_ReachesTheModulesThatDependOnTheFile(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod":        mod,
		"a.go":          "package m\n\nfunc F() {}\n",
		"nested/go.mod": "module example.com/nested\n\ngo 1.22\n\nrequire example.com/m v0.0.0\n\nreplace example.com/m => ../\n",
		"nested/n.go":   "package nested\n\nimport \"example.com/m\"\n\nvar _ = m.‸F\n",
	})
	expect(t, "definition", p.definition(t, "nested/n.go"), "a.go:3:F")

	p.edit("a.go", "package m\n\nimport \"container/list\"\n\nfunc F() *list.List { return nil }\n")
	p.edit("nested/n.go", "package nested\n\nimport \"example.com/m\"\n\nvar _ = m.F().‸Len\n")
	expect(t, "definition through unsaved text of another module", unnumbered(p.definition(t, "nested/n.go")), "container/list/list.go Len")
}

func TestClose_OfUnchangedTextReloadsNothing(t *testing.T) {
	p := load(t, map[string]string{"go.mod": mod, "a/a.go": "package a\n\nimport \"errors\"\n\nvar _ = errors.‸New\n"})

	found, err := p.definitionAt(filepath.Join(p.root, "a/a.go"), p.cursors["a/a.go"])
	if err != nil {
		t.Fatal(err)
	}

	loaded := p.nav.modules[0]

	content, err := p.readFile(found[0].Path)
	if err != nil {
		t.Fatal(err)
	}

	p.nav.Edit(found[0].Path, content)
	p.nav.Close(found[0].Path)
	p.definition(t, "a/a.go")

	if p.nav.modules[0] != loaded {
		t.Error("looking at a dependency loaded the module again")
	}
}

// Loading a module again takes seconds in a large one, so an edit to a package
// of another must not.
func TestEdit_OfADependencyInAnotherModuleIsTakenInWithoutLoading(t *testing.T) {
	p := load(t, map[string]string{
		"lib/go.mod":  "module example.com/lib\n\ngo 1.22\n",
		"lib/a/a.go":  "package a\n\ntype T struct{ Name string }\n\nfunc New() T { return T{} }\n",
		"lib/b/b.go":  "package b\n\nimport \"example.com/lib/a\"\n\nfunc Get() a.T { return a.New() }\n",
		"app/go.mod":  "module example.com/app\n\ngo 1.22\n\nrequire example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n",
		"app/app.go":  "package app\n\nimport \"example.com/lib/b\"\n\nvar _ = b.Get().‸Name\n",
		"app/at.go":   "package app\n\nimport \"example.com/lib/a\"\n\nvar _ = a.‸New\n",
		"app/in/i.go": "package in\n\nimport _ \"example.com/app\"\n",
	})
	expect(t, "definition through a dependency", p.definition(t, "app/app.go"), "lib/a/a.go:3:Name")
	expect(t, "definition", p.definition(t, "app/at.go"), "lib/a/a.go:5:New")

	loads := 0
	p.nav.Loading = func() func() {
		loads++
		return func() {}
	}

	p.edit("lib/a/a.go", "package a\n\n// Moved down.\ntype T struct{ Name, Other string }\n\nfunc New() T {\n\treturn T{}\n}\n")
	p.edit("app/app.go", "package app\n\nimport \"example.com/lib/b\"\n\nvar _ = b.Get().‸Other\n")
	expect(t, "a new field through a package that imports the edited one", p.definition(t, "app/app.go"), "lib/a/a.go:4:Other")
	expect(t, "a moved function", p.definition(t, "app/at.go"), "lib/a/a.go:6:New")

	if loads != 0 {
		t.Errorf("%d loads after an edit of a body and a type, want none", loads)
	}

	// A new import changes what there is to list.
	p.edit("lib/a/a.go", "package a\n\nimport \"container/list\"\n\ntype T struct{ Name string }\n\nfunc New() *list.List { return nil }\n")
	p.edit("app/at.go", "package app\n\nimport \"example.com/lib/a\"\n\nvar _ = a.New().‸Len\n")
	expect(t, "definition through a new import", unnumbered(p.definition(t, "app/at.go")), "container/list/list.go Len")

	if loads != 1 {
		t.Errorf("%d loads after a new import, want one", loads)
	}
}

func TestEdit_LeavesNoParseBehind(t *testing.T) {
	p := load(t, map[string]string{
		"lib/go.mod": "module example.com/lib\n\ngo 1.22\n",
		"lib/a.go":   "package lib\n\nfunc F() {}\n",
		"app/go.mod": "module example.com/app\n\ngo 1.22\n\nrequire example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n",
		"app/app.go": "package app\n\nimport \"example.com/lib\"\n\nvar _ = lib.‸F\n",
	})

	// The trees each module holds after an edit of the file in one and the file
	// of the other it depends on.
	held := func(body string) []int {
		p.edit("lib/a.go", "package lib\n\nfunc F() { "+body+" }\n")
		p.edit("app/app.go", "package app\n\nimport \"example.com/lib\"\n\nvar _ = lib.‸F // "+body+"\n")
		p.definition(t, "app/app.go")

		var counts []int

		for _, m := range p.nav.modules {
			n := 0
			for range m.set.Primary().Workspace.FileSet.Iterate {
				n++
			}

			counts = append(counts, n)
		}

		return counts
	}

	first := held("")

	held("_ = 1")

	if last := held("_ = 2"); !slices.Equal(first, last) {
		t.Errorf("files in the file sets: %v after one edit, %v after three", first, last)
	}
}
