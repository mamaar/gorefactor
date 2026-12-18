package watch

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/fsnotify/fsnotify"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// bufio must come from the universe ext was checked in, or Take rejects it.
func TestUpdater_ModifyAddingAnImportResolvesIt(t *testing.T) {
	tmp := t.TempDir()
	for name, content := range map[string]string{
		"ext/go.mod":   "module example.org/ext\n\ngo 1.22\n",
		"ext/ext.go":   "package ext\n\nimport \"io\"\n\ntype T struct{}\n\nfunc Take[T any](func(io.Reader) T) {}\n",
		"other/go.mod": "module example.org/other\n\ngo 1.22\n",
		"other/o.go":   "package other\n\nfunc F() {}\n",
		"m/go.mod": `module example.com/m

go 1.22

require (
	example.org/ext v0.0.0
	example.org/other v0.0.0
)

replace (
	example.org/ext => ../ext
	example.org/other => ../other
)
`,
		"m/c/c.go": "package c\n\nimport \"example.org/ext\"\n\nvar V ext.T\n",
		"m/a/a.go": "package a\n\nimport \"example.org/ext\"\n\nvar F = ext.Take[int]\n",
	} {
		writeFile(t, filepath.Join(tmp, name), content)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	set, err := analysis.LoadWorkspaceSet(filepath.Join(tmp, "m"), analysis.DefaultBuildConfig(), logger)
	if err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(tmp, "m", "a")
	typedPackage(t, set.Primary(), dir)
	typedPackage(t, set.Primary(), filepath.Join(tmp, "m", "c"))

	path := filepath.Join(dir, "a.go")
	writeFile(t, path, `package a

import (
	"bufio"

	"example.com/m/c"
	"example.org/ext"
	"example.org/other"
)

func init() {
	ext.Take(bufio.NewReader)
	other.F()
}

var _ ext.T = c.V
`)
	NewUpdater(set, logger).HandleChanges([]ChangeEvent{{Path: path, Op: fsnotify.Write}})
	typedPackage(t, set.Primary(), dir)
}

func TestUpdater_ARemovedPackageIsNotFoundAmongTheDependencies(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.22\n\nrequire example.org/missing v0.0.0\n",
		"a/a.go": "package a\n\nimport (\n\t_ \"example.com/m/b\"\n\t_ \"example.org/missing\"\n)\n",
		"b/b.go": "package b\n",
	} {
		writeFile(t, filepath.Join(root, name), content)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	set, err := analysis.LoadWorkspaceSet(root, analysis.DefaultBuildConfig(), logger)
	if err != nil {
		t.Fatal(err)
	}

	set.Primary().WarmExternals()

	path := filepath.Join(root, "b", "b.go")

	err = os.Remove(path)
	if err != nil {
		t.Fatal(err)
	}

	NewUpdater(set, logger).HandleChanges([]ChangeEvent{{Path: path, Op: fsnotify.Remove}})

	pkg, err := set.Primary().Parser.Importer().Import("example.com/m/b")
	if err == nil {
		t.Errorf("imported %v", pkg)
	}
}

func TestUpdater_AddingAnImportLeavesUnrelatedPackagesChecked(t *testing.T) {
	u, set, root := setupViews(t, map[string]string{
		"a/a.go": "package a\n\nimport \"errors\"\n\nvar A = errors.New(\"a\")\n",
		"b/b.go": "package b\n\nimport \"context\"\n\nvar B context.Context\n",
		"c/c.go": "package c\n\nimport \"example.com/test/b\"\n\nvar C = b.B\n",
	})

	v := builtViews(t, set, 1)[0]
	for _, dir := range []string{"a", "b", "c"} {
		typedPackage(t, v, filepath.Join(root, dir))
	}

	kept := v.Workspace.Packages[filepath.Join(root, "b")].TypesPkg

	path := filepath.Join(root, "a", "a.go")
	// net/http takes a context.Context, which must be the one package b holds.
	writeFile(t, path, "package a\n\nimport (\n\t\"net/http\"\n\n\t\"example.com/test/b\"\n)\n\nvar A, _ = http.NewRequestWithContext(b.B, \"\", \"\", nil)\n")
	u.HandleChanges([]ChangeEvent{{Path: path, Op: fsnotify.Write}})
	typedPackage(t, v, filepath.Join(root, "a"))

	if v.Workspace.Packages[filepath.Join(root, "b")].TypesPkg != kept || !v.Workspace.Packages[filepath.Join(root, "c")].TypesChecked {
		t.Error("a new import in package a dropped the type information of packages that do not import a")
	}
}
