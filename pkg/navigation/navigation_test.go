package navigation

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// project is a folder of files, some holding a cursor marked by "‸", and its navigator.
type project struct {
	root    string
	cursors map[string]int // offset of the mark, by file
	nav     *Navigator
}

func load(t *testing.T, files map[string]string) *project {
	t.Helper()

	p := &project{root: t.TempDir(), cursors: make(map[string]int)}
	for name, content := range files {
		p.write(t, name, content)
	}

	p.nav = New(slog.New(slog.NewTextHandler(io.Discard, nil)), p.root)

	return p
}

func (p *project) write(t *testing.T, name, content string) {
	t.Helper()

	before, after, marked := strings.Cut(content, "‸")
	if marked {
		p.cursors[name] = len(before)
	}

	path := filepath.Join(p.root, name)

	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(path, []byte(before+after), 0o644)
	if err != nil {
		t.Fatal(err)
	}
}

func (p *project) definitionAt(path string, offset int) ([]Location, error) {
	s, err := p.nav.Snapshot()
	if err != nil {
		return nil, err
	}
	defer s.Release()

	return s.Definition(context.Background(), path, offset)
}

func (p *project) referencesAt(path string, offset int) (*References, error) {
	s, err := p.nav.Snapshot()
	if err != nil {
		return nil, err
	}
	defer s.Release()

	return s.References(context.Background(), path, offset)
}

// readFile is the text lookups answer for.
func (p *project) readFile(path string) ([]byte, error) { return p.nav.open.ReadFile(path) }

// show renders a location as file:line:text, the file relative to the project
// or to GOROOT's src.
func (p *project) show(t *testing.T, l Location) string {
	t.Helper()

	content, err := p.readFile(l.Path)
	if err != nil {
		t.Fatal(err)
	}

	name, ok := strings.CutPrefix(l.Path, p.root+"/")
	if !ok {
		_, name, _ = strings.Cut(l.Path, "/src/")
	}

	return fmt.Sprintf("%s:%d:%s", name, strings.Count(string(content[:l.Offset]), "\n")+1, content[l.Offset:l.End])
}

func (p *project) definition(t *testing.T, name string) []string {
	t.Helper()

	locations, err := p.definitionAt(filepath.Join(p.root, name), p.cursors[name])
	if err != nil {
		t.Fatal(err)
	}

	var out []string
	for _, l := range locations {
		out = append(out, p.show(t, l))
	}

	return out
}

// references lists the declaration first, then the uses.
func (p *project) references(t *testing.T, name string) []string {
	t.Helper()

	refs, err := p.referencesAt(filepath.Join(p.root, name), p.cursors[name])
	if err != nil {
		t.Fatal(err)
	}

	out := []string{p.show(t, refs.Declarations[0])}
	for _, l := range refs.Uses {
		out = append(out, p.show(t, l))
	}

	return out
}

func expect(t *testing.T, what string, got []string, want ...string) {
	t.Helper()

	if !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

const mod = "module example.com/m\n\ngo 1.22\n"

func TestDefinition(t *testing.T) {
	for name, tc := range map[string]struct {
		src  string
		want string
	}{
		"function":          {"package a\n\nfunc F() {}\n\nvar _ = ‸F\n", "a.go:3:F"},
		"just after a name": {"package a\n\nfunc F() {}\n\nfunc init() { F‸() }\n", "a.go:3:F"},
		"local variable":    {"package a\n\nfunc F(x int) int {\n\treturn ‸x\n}\n", "a.go:3:x"},
		"embedded type":     {"package a\n\ntype T struct{}\n\ntype S struct {\n\t‸T\n}\n", "a.go:3:T"},
		"generic method":    {"package a\n\ntype G[T any] struct{}\n\nfunc (G[T]) M() {}\n\nfunc init() { G[int]{}.‸M() }\n", "a.go:5:M"},
		"type switch":       {"package a\n\nfunc F(v any) {\n\tswitch ‸x := v.(type) {\n\tcase int:\n\t\t_ = x\n\t}\n}\n", "a.go:4:x"},
		"type switch use":   {"package a\n\nfunc F(v any) {\n\tswitch x := v.(type) {\n\tcase int:\n\t\t_ = ‸x\n\t}\n}\n", "a.go:4:x"},
		"builtin function":  {"package a\n\nvar _ = ‸len(\"\")\n", "builtin/builtin.go:LINE:len"},
		"builtin method":    {"package a\n\nfunc F(err error) string { return err.‸Error() }\n", "builtin/builtin.go:LINE:Error"},
		"unsafe":            {"package a\n\nimport \"unsafe\"\n\nvar _ unsafe.‸Pointer\n", "unsafe/unsafe.go:LINE:Pointer"},
		"standard library":  {"package a\n\nimport \"strings\"\n\nvar _ = strings.‸Cut\n", "strings/strings.go:LINE:Cut"},
		"package name":      {"package a\n\nimport s \"strings\"\n\nvar _ = ‸s.Cut\n", "a.go:3:s"},
	} {
		t.Run(name, func(t *testing.T) {
			p := load(t, map[string]string{"go.mod": mod, "a.go": tc.src})
			got := p.definition(t, "a.go")

			if strings.Contains(tc.want, "LINE") && len(got) == 1 {
				parts := strings.Split(got[0], ":")
				got[0] = parts[0] + ":LINE:" + parts[2]
			}

			expect(t, "definition", got, tc.want)
		})
	}
}

func TestDefinition_OfAnImportPathIsThePackagesFiles(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod":      mod,
		"a/a.go":      "package a\n\nimport \"example.com/m/b‸\"\n\nvar _ = b.B\n",
		"b/b.go":      "package b\n\nvar B int\n",
		"b/c.go":      "package b\n",
		"b/b_test.go": "package b\n",
	})

	expect(t, "definition", p.definition(t, "a/a.go"), "b/b.go:1:b", "b/c.go:1:b")
}

func TestDefinition_WithoutAnIdentifier(t *testing.T) {
	p := load(t, map[string]string{"go.mod": mod, "a.go": "package a\n\n// ‸comment\n"})

	_, err := p.definitionAt(filepath.Join(p.root, "a.go"), p.cursors["a.go"])
	if err == nil {
		t.Error("no error for a position inside a comment")
	}
}

func TestDefinition_FromAFileOfAnotherBuildConfiguration(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod":       mod,
		"a.go":         "package a\n",
		"a_windows.go": "package a\n\nimport \"syscall\"\n\nvar h syscall.Handle\n\nvar _ = ‸h\n",
	})

	expect(t, "definition", p.definition(t, "a_windows.go"), "a_windows.go:5:h")
	expect(t, "references", p.references(t, "a_windows.go"), "a_windows.go:5:h", "a_windows.go:7:h")
}

func TestDefinition_FromInsideTheStandardLibrary(t *testing.T) {
	p := load(t, map[string]string{"go.mod": mod, "a.go": "package a\n\nimport \"strings\"\n\nvar _ = strings.‸Cut\n"})

	cut, err := p.definitionAt(filepath.Join(p.root, "a.go"), p.cursors["a.go"])
	if err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(cut[0].Path)
	if err != nil {
		t.Fatal(err)
	}

	// Contains calls Index, which only a check of function bodies resolves.
	call := strings.Index(string(content), "return Index(") + len("return ")

	index, err := p.definitionAt(cut[0].Path, call)
	if err != nil {
		t.Fatal(err)
	}

	if len(index) != 1 || !strings.HasSuffix(p.show(t, index[0]), ":Index") {
		t.Errorf("definition = %v", index)
	}
}

func TestReferences_KeepFilesWithSyntaxErrors(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod":   mod,
		"a/a.go":   "package a\n\ntype ‸T struct{}\n",
		"a/bad.go": "package a\n\nvar x T\n\nfunc broken( {\n",
		"b/b.go":   "package b\n\nimport \"example.com/m/a\"\n\nvar _ a.T\n\nfunc broken() { a.\n",
	})

	expect(t, "references", p.references(t, "a/a.go"), "a/a.go:3:T", "a/bad.go:3:T", "b/b.go:5:T")
}

func TestDefinition_InAFileWithManySyntaxErrors(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod": mod,
		"a.go":   "package a\n\nfunc F() {}\n\nvar _ = ‸F\n\n" + strings.Repeat("var = 1\n\n", 20),
	})

	expect(t, "definition", p.definition(t, "a.go"), "a.go:3:F")
}

func TestReferences_KeepTestFilesWhoseImportsAreMissing(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod":      mod,
		"a.go":        "package a\n\nfunc ‸F() {}\n",
		"a_test.go":   "package a\n\nimport \"example.org/missing\"\n\nfunc init() { missing.Do(F) }\n",
		"ext_test.go": "package a_test\n\nimport (\n\t\"example.com/m\"\n\t\"example.org/missing\"\n)\n\nfunc init() { missing.Do(a.F) }\n",
	})

	expect(t, "references", p.references(t, "a.go"), "a.go:3:F", "a_test.go:5:F", "ext_test.go:8:F")
}

func TestReferences_FollowInterfaceSatisfactionBothWays(t *testing.T) {
	files := map[string]string{
		"go.mod":     mod,
		"i/i.go":     "package i\n\ntype I interface {\n\t‸Do()\n}\n\nfunc Use(v I) { v.Do() }\n",
		"x/x.go":     "package x\n\ntype X struct{}\n\nfunc (*X) ‸Do() {}\n\nfunc Use(v *X) { v.Do() }\n",
		"y/y.go":     "package y\n\ntype Y struct{}\n\nfunc (Y) Do() {}\n\nfunc Use(v Y) { v.Do() }\n",
		"other/o.go": "package other\n\ntype O struct{}\n\nfunc (O) Do(int) {}\n\nfunc Use(v O) { v.Do(1) }\n",
	}
	p := load(t, files)

	expect(t, "references to I.Do", p.references(t, "i/i.go"), "i/i.go:4:Do", "i/i.go:7:Do", "x/x.go:7:Do", "y/y.go:7:Do")
	expect(t, "references to X.Do", p.references(t, "x/x.go"), "x/x.go:5:Do", "i/i.go:7:Do", "x/x.go:7:Do")
}

func TestReferences_OfAStandardInterfaceMethodFindImplementations(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod": mod,
		"a.go":   "package a\n\nimport \"io\"\n\ntype W struct{}\n\nfunc (W) Write([]byte) (int, error) { return 0, nil }\n\nfunc F(w io.Writer) {\n\tw.‸Write(nil)\n\tW{}.Write(nil)\n}\n",
	})

	expect(t, "uses", p.references(t, "a.go")[1:], "a.go:10:Write", "a.go:11:Write")
}

func TestReferences_OfATypeSwitchVariable(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod": mod,
		"a.go":   "package a\n\nfunc F(v any) {\n\tswitch ‸x := v.(type) {\n\tcase int:\n\t\t_ = x\n\tcase string:\n\t\t_ = x\n\t}\n}\n",
	})

	expect(t, "references", p.references(t, "a.go"), "a.go:4:x", "a.go:6:x", "a.go:8:x")
}

func TestReferences_OfAnImportPathAreUsesOfItsName(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod": mod,
		"a.go":   "package a\n\nimport \"‸strings\"\n\nvar _ = strings.Cut\n",
		"b.go":   "package a\n\nimport s \"‸strings\"\n\nvar _ = s.Cut\n",
	})

	expect(t, "references", p.references(t, "a.go"), "a.go:3:\"strings\"", "a.go:5:strings")
	expect(t, "references", p.references(t, "b.go"), "b.go:3:s", "b.go:5:s")
}

func TestModulesBelowTheRootAreSeparateButSearchedTogether(t *testing.T) {
	p := load(t, map[string]string{
		"lib/go.mod":   "module example.com/lib\n\ngo 1.22\n",
		"lib/lib.go":   "package lib\n\ntype Doer interface{ ‸Do() }\n\nfunc Run(d Doer) { d.Do() }\n",
		"app/go.mod":   "module example.com/app\n\ngo 1.22\n\nrequire example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n",
		"app/app.go":   "package app\n\nimport \"example.com/lib\"\n\ntype T struct{}\n\nfunc (T) Do() {}\n\nfunc F(d lib.‸Doer) {\n\td.Do()\n\tT{}.Do()\n}\n",
		"alone/go.mod": "module example.com/alone\n\ngo 1.22\n",
		"alone/a.go":   "package alone\n\nfunc F() {}\n",
	})

	expect(t, "definition", p.definition(t, "app/app.go"), "lib/lib.go:3:Doer")
	expect(t, "references", p.references(t, "lib/lib.go"),
		"lib/lib.go:3:Do", "app/app.go:10:Do", "app/app.go:11:Do", "lib/lib.go:5:Do")
}

func TestChanged(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod": mod,
		"a/a.go": "package a\n\nfunc ‸F() {}\n",
		"b/b.go": "package b\n\nimport \"example.com/m/a\"\n\nvar _ = a.F\n",
	})
	expect(t, "references at first", p.references(t, "a/a.go"), "a/a.go:3:F", "b/b.go:5:F")

	p.write(t, "a/a.go", "package a\n\n// Moved down.\nfunc ‸F() {}\n")
	p.write(t, "c/c.go", "package c\n\nimport \"example.com/m/a\"\n\nvar _ = a.F\n")

	err := os.Remove(filepath.Join(p.root, "b/b.go"))
	if err != nil {
		t.Fatal(err)
	}

	p.changed(t, "a/a.go", "b/b.go", "c/c.go")
	expect(t, "references after a step", p.references(t, "a/a.go"), "a/a.go:4:F", "c/c.go:5:F")

	p.write(t, "go.mod", "module example.com/renamed\n\ngo 1.22\n")
	p.write(t, "c/c.go", "package c\n\nimport \"example.com/renamed/a\"\n\nvar _ = a.F\n")
	p.changed(t, "go.mod", "c/c.go")
	expect(t, "references after go.mod changed", p.references(t, "a/a.go"), "a/a.go:4:F", "c/c.go:5:F")
}

func (p *project) changed(t *testing.T, names ...string) {
	t.Helper()

	paths := make([]string, len(names))
	for i, name := range names {
		paths[i] = filepath.Join(p.root, name)
	}

	err := p.nav.Changed(paths)
	if err != nil {
		t.Fatal(err)
	}
}

// cgo compiles rewritten copies of its files, which must not be what is searched.
func TestDefinition_InACgoDependencyIsTheSourceFile(t *testing.T) {
	t.Setenv("CGO_ENABLED", "1")

	p := load(t, map[string]string{
		"app/go.mod": "module example.com/app\n\ngo 1.22\n\nrequire example.org/c v0.0.0\n\nreplace example.org/c => ../_c\n",
		"app/a.go":   "package app\n\nimport \"example.org/c\"\n\nvar _ = c.‸Add\n",
		"_c/go.mod":  "module example.org/c\n\ngo 1.22\n",
		"_c/c.go":    "package c\n\n// static int one(void) { return 1; }\nimport \"C\"\n\nfunc Add(n int) int { return n + int(C.one()) }\n",
	})

	expect(t, "definition", p.definition(t, "app/a.go"), "_c/c.go:6:Add")

	p.cursors["_c/c.go"] = strings.Index("package c\n\n// static int one(void) { return 1; }\nimport \"C\"\n\nfunc Add(n int) int { return n", "n int")
	expect(t, "references inside it", p.references(t, "_c/c.go"), "_c/c.go:6:n")

	p.cursors["_c/c.go"] = strings.Index("package c\n\n// static int one(void) { return 1; }\nimport \"C\"\n\nfunc Add(", "Add(")
	expect(t, "references from inside it", p.references(t, "_c/c.go"), "_c/c.go:6:Add", "app/a.go:5:Add")

	p.cursors["app/a.go"] = strings.Index("package app\n\nimport \"example.org/c\"", "example")
	expect(t, "definition of its path", p.definition(t, "app/a.go"), "_c/c.go:1:c")
}

func TestReferences_OfAMethodIncludeInterfacesDeclaredOutsideItsModule(t *testing.T) {
	p := load(t, map[string]string{
		"lib/go.mod": "module example.com/lib\n\ngo 1.22\n",
		"lib/lib.go": "package lib\n\ntype Doer interface{ Do() }\n\nfunc Run(d Doer) { d.Do() }\n",
		"app/go.mod": "module example.com/app\n\ngo 1.22\n\nrequire example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n",
		"app/app.go": "package app\n\nimport \"example.com/lib\"\n\ntype T struct{}\n\nfunc (T) ‸Do() {}\n\nfunc F(d lib.Doer) { d.Do() }\n",
		"app/w.go":   "package app\n\nimport \"io\"\n\ntype W struct{}\n\nfunc (W) ‸Write([]byte) (int, error) { return 0, nil }\n\nfunc G(w io.Writer) { w.Write(nil) }\n",
		"app/e.go":   "package app\n\ntype E struct{}\n\nfunc (E) ‸Error() string { return \"\" }\n\nfunc H(e E) { _ = e.Error() }\n",
		"app/x/x.go": "package x\n\nimport \"io\"\n\nfunc G(w io.Writer) { w.Write(nil) }\n",
	})

	expect(t, "references to T.Do", p.references(t, "app/app.go"), "app/app.go:7:Do", "app/app.go:9:Do", "lib/lib.go:5:Do")
	// An interface of the standard library counts in the method's package only.
	expect(t, "references to W.Write", p.references(t, "app/w.go"), "app/w.go:7:Write", "app/w.go:9:Write")
	expect(t, "references to E.Error", p.references(t, "app/e.go"), "app/e.go:5:Error", "app/e.go:7:Error")
}

func TestChanged_ReachesTheModulesThatDependOnTheFile(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod":        "module example.com/m\n\ngo 1.22\n",
		"a.go":          "package m\n\nfunc ‸F() {}\n",
		"nested/go.mod": "module example.com/nested\n\ngo 1.22\n\nrequire example.com/m v0.0.0\n\nreplace example.com/m => ../\n",
		"nested/n.go":   "package nested\n\nimport \"example.com/m\"\n\nvar _ = m.‸F\n",
		"nested/p.go":   "package nested\n\nimport \"example.com/m/p\"\n\nvar _ = p.‸P\n",
		"nested/q.go":   "package nested\n\nimport \"example.com/nested/x\"\n\nvar _ = x.‸X\n",
		"nested/x/x.go": "package x\n\nvar X int\n",
	})
	expect(t, "definition", p.definition(t, "nested/n.go"), "a.go:3:F")
	expect(t, "definition in the nested module", p.definition(t, "nested/q.go"), "nested/x/x.go:3:X")
	expect(t, "references", p.references(t, "a.go"), "a.go:3:F", "nested/n.go:5:F")

	p.write(t, "a.go", "package m\n\n// Moved down.\nfunc ‸F() {}\n")
	p.changed(t, "a.go")
	expect(t, "definition after an edit", p.definition(t, "nested/n.go"), "a.go:4:F")
	expect(t, "references after an edit", p.references(t, "a.go"), "a.go:4:F", "nested/n.go:5:F")

	p.write(t, "nested/n.go", "package nested\n\nimport \"example.com/m\"\n\n// Moved down.\nvar _ = m.‸F\n")
	p.changed(t, "nested/n.go")
	expect(t, "references after the user moved", p.references(t, "a.go"), "a.go:4:F", "nested/n.go:6:F")

	p.write(t, "p/p.go", "package p\n\nvar P int\n")
	p.changed(t, "p/p.go")
	expect(t, "definition in a new package", p.definition(t, "nested/p.go"), "p/p.go:3:P")
}

func TestChanged_PackageClauseRenamedInAllFilesAtOnce(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod":      mod,
		"a/a.go":      "package a\n\nfunc ‸F() {}\n",
		"a/a_test.go": "package a\n\nvar _ = F\n",
	})
	expect(t, "references", p.references(t, "a/a.go"), "a/a.go:3:F", "a/a_test.go:3:F")

	p.write(t, "a/a.go", "package b\n\nfunc ‸F() {}\n")
	p.write(t, "a/a_test.go", "package b\n\nvar _ = F\n")
	p.changed(t, "a/a.go", "a/a_test.go")
	expect(t, "references", p.references(t, "a/a.go"), "a/a.go:3:F", "a/a_test.go:3:F")
}

func TestChanged_DirectoryReplacedByAFile(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod": mod,
		"a/a.go": "package a\n\nfunc ‸F() {}\n",
		"b/b.go": "package b\n\nimport \"example.com/m/a\"\n\nvar _ = a.F\n",
	})
	expect(t, "references", p.references(t, "a/a.go"), "a/a.go:3:F", "b/b.go:5:F")

	err := os.RemoveAll(filepath.Join(p.root, "b"))
	if err != nil {
		t.Fatal(err)
	}

	p.write(t, "b", "")
	p.changed(t, "b/b.go", "b")
	expect(t, "references", p.references(t, "a/a.go"), "a/a.go:3:F")
}

func TestLookupsTryAFailedLoadAgain(t *testing.T) {
	p := load(t, map[string]string{"go.mod": mod, "a.go": "package a\n\nvar _ = ‸F\n\nfunc F() {}\n"})
	expect(t, "definition", p.definition(t, "a.go"), "a.go:5:F")

	p.write(t, "a.go", "package a\n\nvar _ = ‸F\n\n// Moved down.\nfunc F() {}\n")

	// A root that cannot be listed, whose files can still be named.
	err := os.Chmod(p.root, 0o300)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(p.root, 0o755) })

	_, err = os.ReadDir(p.root)
	if err == nil {
		t.Skip("permissions do not bind this user")
	}

	err = p.nav.Changed([]string{filepath.Join(p.root, "go.mod"), filepath.Join(p.root, "a.go")})
	if err == nil {
		t.Error("no error for a root that cannot be read")
	}

	_, err = p.definitionAt(filepath.Join(p.root, "a.go"), p.cursors["a.go"])
	if err == nil {
		t.Error("an answer from before the change")
	}

	err = os.Chmod(p.root, 0o755)
	if err != nil {
		t.Fatal(err)
	}

	expect(t, "definition", p.definition(t, "a.go"), "a.go:6:F")
}

func TestAModuleItsGoWorkDoesNotUseHasItsDependencies(t *testing.T) {
	t.Setenv("GOWORK", "")

	p := load(t, map[string]string{
		"go.work":    "go 1.22\n\nuse ./lib\n",
		"lib/go.mod": "module example.com/lib\n\ngo 1.22\n",
		"lib/lib.go": "package lib\n\nvar V int\n",
		"app/go.mod": "module example.com/app\n\ngo 1.22\n\nrequire example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n",
		"app/app.go": "package app\n\nimport \"example.com/lib\"\n\nvar _ = lib.‸V\n",
	})

	expect(t, "definition", p.definition(t, "app/app.go"), "lib/lib.go:3:V")
}

func TestAFolderInsideAModuleIsPartOfIt(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod":     mod,
		"a/a.go":     "package a\n\nfunc F() {}\n",
		"sub/b/b.go": "package b\n\nimport \"example.com/m/a\"\n\nvar _ = a.‸F\n",
	})
	p.nav = New(slog.New(slog.NewTextHandler(io.Discard, nil)), filepath.Join(p.root, "sub"))

	expect(t, "definition", p.definition(t, "sub/b/b.go"), "a/a.go:3:F")
}

func TestAnImportWithoutQuotes(t *testing.T) {
	p := load(t, map[string]string{"go.mod": mod, "a.go": "package a\n\nimport (\n\tfmt\n)\n\nfunc F() {}\n\nvar _ = ‸F\n"})

	expect(t, "definition", p.definition(t, "a.go"), "a.go:7:F")
}

func TestLookups_EndWithTheirContext(t *testing.T) {
	p := load(t, map[string]string{"go.mod": mod, "a.go": "package a\n\nfunc ‸F() {}\n"})

	s, err := p.nav.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Release()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err = s.References(ctx, filepath.Join(p.root, "a.go"), p.cursors["a.go"])
	if !errors.Is(err, context.Canceled) {
		t.Errorf("references = %v, want the context's error", err)
	}

	checked := s.n.modules[0].set.Primary().Workspace.Packages[p.root].TypesChecked
	if checked {
		t.Error("a package was checked for a lookup that had ended")
	}
}

func TestNavigator_SearchesEveryFolder(t *testing.T) {
	a := load(t, map[string]string{"go.mod": mod, "a.go": "package a\n\nfunc F() {}\n\nvar _ = ‸F\n"})
	b := load(t, map[string]string{"go.mod": "module example.com/b\n\ngo 1.22\n", "b.go": "package b\n\nfunc G() {}\n\nvar _ = ‸G\n"})

	a.nav.SetFolders(a.root, b.root)
	expect(t, "definition in the first", a.definition(t, "a.go"), "a.go:3:F")

	found, err := a.definitionAt(filepath.Join(b.root, "b.go"), b.cursors["b.go"])
	if err != nil || len(found) != 1 || found[0].Path != filepath.Join(b.root, "b.go") {
		t.Errorf("definition in the second = %v, %v", found, err)
	}

	a.nav.SetFolders(b.root)

	_, err = a.definitionAt(filepath.Join(a.root, "a.go"), a.cursors["a.go"])
	if err == nil {
		t.Error("a folder that was removed is still answered for")
	}
}

// Checking the function bodies of one dependency forgets the files of the last.
func TestLookups_InDifferentDependenciesAtOnce(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod": mod,
		"a.go":   "package a\n\nimport (\n\t\"errors\"\n)\n\nvar _ = errors.‸New\n",
		"b.go":   "package a\n\nimport \"unicode/utf8\"\n\nvar _ = utf8.‸RuneLen\n",
	})

	var wg sync.WaitGroup

	for _, file := range []string{"a.go", "b.go"} {
		found, err := p.definitionAt(filepath.Join(p.root, file), p.cursors[file])
		if err != nil {
			t.Fatal(err)
		}

		wg.Go(func() {
			for range 300 {
				again, err := p.definitionAt(found[0].Path, found[0].Offset)
				if err != nil || !slices.Equal(again, found) {
					t.Errorf("definition in %s = %v, %v", found[0].Path, again, err)
					return
				}
			}
		})
	}

	wg.Wait()
}
