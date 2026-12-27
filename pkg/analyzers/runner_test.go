package analyzers_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/errorwrap"
	"github.com/mamaar/gorefactor/pkg/analyzers/filedata"
	"github.com/mamaar/gorefactor/pkg/analyzers/nilnil"
	"github.com/mamaar/gorefactor/pkg/analyzers/unusedexport"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

const bareReturn = `
func foo() error {
	err := bar()
	if err != nil {
		return err
	}
	return nil
}

func bar() error { return nil }
`

func TestRun_IncludesInPackageAndExternalTestFiles(t *testing.T) {
	fset := token.NewFileSet()
	pkg := &types.Package{
		Name:      "lib",
		Path:      "test/lib",
		Files:     map[string]*types.File{},
		TestFiles: map[string]*types.File{},
	}
	add := func(files map[string]*types.File, name, src string) {
		astFile, err := parser.ParseFile(fset, name, src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}

		files[name] = &types.File{Path: name, AST: astFile, OriginalContent: []byte(src), Package: pkg}
	}
	add(pkg.Files, "lib.go", "package lib\n"+bareReturn)
	add(pkg.TestFiles, "lib_test.go", "package lib\n"+bareReturn)
	add(pkg.TestFiles, "lib_ext_test.go", "package lib_test\n"+bareReturn)
	ws := &types.Workspace{Packages: map[string]*types.Package{"test/lib": pkg}, FileSet: fset}

	rr, err := analyzers.Run(ws, errorwrap.Analyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	var files []string
	for _, r := range rr.Result.([]*errorwrap.Result) {
		files = append(files, r.File)
	}

	slices.Sort(files)

	want := []string{"lib.go", "lib_ext_test.go", "lib_test.go"}
	if !slices.Equal(files, want) {
		t.Fatalf("findings in %v, want %v", files, want)
	}
}

func TestRun_ExternalTestPackageWithoutTypeInfoIsListedAsSkipped(t *testing.T) {
	fset := token.NewFileSet()
	src := "package lib_test\n" + bareReturn

	astFile, err := parser.ParseFile(fset, "lib_ext_test.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}

	pkg := &types.Package{
		Name:                 "lib",
		Path:                 "test/lib",
		ImportPath:           "test/lib",
		Files:                map[string]*types.File{},
		TestFiles:            map[string]*types.File{"lib_ext_test.go": {Path: "lib_ext_test.go", AST: astFile, OriginalContent: []byte(src)}},
		ExternalTestTypesPkg: gotypes.NewPackage("test/lib", "lib_test"),
	}
	ws := &types.Workspace{Packages: map[string]*types.Package{"test/lib": pkg}, FileSet: fset}

	rr, err := analyzers.Run(ws, errorwrap.Analyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(rr.Skipped, []string{"test/lib_test"}) {
		t.Fatalf("skipped = %v, want [test/lib_test]", rr.Skipped)
	}
}

func excludedTestFilePackage(t *testing.T) *types.Workspace {
	t.Helper()

	fset := token.NewFileSet()
	pkg := &types.Package{
		Name:              "lib",
		Path:              "test/lib",
		ImportPath:        "test/lib",
		Files:             map[string]*types.File{},
		TestFiles:         map[string]*types.File{},
		ExcludedTestFiles: map[string]error{"bad_test.go": gotypes.Error{Msg: "undefined: x"}},
	}

	for _, name := range []string{"good_test.go", "bad_test.go"} {
		astFile, err := parser.ParseFile(fset, name, "package lib\n", 0)
		if err != nil {
			t.Fatal(err)
		}

		pkg.TestFiles[name] = &types.File{Path: name, AST: astFile, Package: pkg}
	}

	return &types.Workspace{Packages: map[string]*types.Package{"test/lib": pkg}, FileSet: fset}
}

func fileCounter(despiteErrors bool) (*analysis.Analyzer, *int) {
	var seen int

	return &analysis.Analyzer{
		Name:             "filecount",
		Doc:              "counts files",
		RunDespiteErrors: despiteErrors,
		Run: func(pass *analysis.Pass) (any, error) {
			seen = len(pass.Files)
			return nil, nil //nolint:nilnil // an analyzer without a result
		},
	}, &seen
}

func TestRun_RunDespiteErrorsAnalyzerStillSeesExcludedTestFiles(t *testing.T) {
	a, seen := fileCounter(true)

	rr, err := analyzers.Run(excludedTestFilePackage(t), a, "")
	if err != nil {
		t.Fatal(err)
	}

	if *seen != 2 || len(rr.Skipped) != 0 {
		t.Fatalf("saw %d files, skipped %v; want both files and nothing skipped", *seen, rr.Skipped)
	}
}

func TestRun_ExcludedTestFileIsListedAsSkippedForStrictAnalyzers(t *testing.T) {
	a, seen := fileCounter(false)

	rr, err := analyzers.Run(excludedTestFilePackage(t), a, "")
	if err != nil {
		t.Fatal(err)
	}

	if *seen != 1 || !slices.Equal(rr.Skipped, []string{"test/lib (bad_test.go)"}) {
		t.Fatalf("saw %d files, skipped %v; want 1 file and [test/lib (bad_test.go)]", *seen, rr.Skipped)
	}
}

func TestRun_ReadFileReturnsTheBufferNotTheFileOnDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lib.go")

	err := os.WriteFile(path, []byte("package saved\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	// The //line directive must not change which file is read.
	const buffer = "//line other.go:1\npackage lib\n"

	fset := token.NewFileSet()

	astFile, err := parser.ParseFile(fset, path, buffer, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}

	pkg := &types.Package{
		Name:  "lib",
		Path:  "test/lib",
		Files: map[string]*types.File{"lib.go": {Path: path, AST: astFile, OriginalContent: []byte(buffer)}},
	}
	ws := &types.Workspace{Packages: map[string]*types.Package{"test/lib": pkg}, FileSet: fset}

	a := &analysis.Analyzer{
		Name:     "content",
		Doc:      "returns file content",
		Requires: []*analysis.Analyzer{filedata.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			_, err := pass.ReadFile("unknown.go")
			if err == nil {
				t.Error("reading a file outside the package succeeded")
			}

			return string(pass.ResultOf[filedata.Analyzer].(*filedata.Data).Content[pass.Files[0]]), nil
		},
	}

	rr, err := analyzers.Run(ws, a, "")
	if err != nil {
		t.Fatal(err)
	}

	if rr.Result != buffer {
		t.Fatalf("content = %q, want %q", rr.Result, buffer)
	}
}

func TestRun_ModuleRuleWithoutItsModuleIsAnError(t *testing.T) {
	fset := token.NewFileSet()

	astFile, err := parser.ParseFile(fset, "lib.go", "package lib\n", 0)
	if err != nil {
		t.Fatal(err)
	}

	file := &types.File{Path: "lib.go", AST: astFile}
	pkg := &types.Package{Name: "lib", Path: "test/lib", Files: map[string]*types.File{"lib.go": file}}
	ws := &types.Workspace{Packages: map[string]*types.Package{"test/lib": pkg}, FileSet: fset}

	_, err = analyzers.Run(ws, unusedexport.Analyzer, "")
	if err == nil {
		t.Error("no error")
	}
}

func TestRun_PackagesWithTheSameNameKeepTheirOwnResults(t *testing.T) {
	const source = "func f() (*int, error) { return nil, nil }"

	tests := map[string]map[string]string{
		"external tests of foo and package foo_test": {
			"go.mod":          "module example.com/m\n\ngo 1.22\n",
			"foo/foo.go":      "package foo\n",
			"foo/x_test.go":   "package foo_test\n\n" + source + "\n",
			"foo_test/foo.go": "package bar\n\n" + source + " //nolint:nilnil\n",
		},
		"no go.mod": {
			"a/a.go": "package a\n\n" + source + "\n",
			"b/b.go": "// Code generated by x. DO NOT EDIT.\n\npackage b\n\n" + source + "\n",
		},
	}
	for name, files := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, files)

			engine := refactor.CreateEngineWithConfig(&refactor.EngineConfig{}, slog.New(slog.NewTextHandler(io.Discard, nil)))

			ws, err := engine.LoadWorkspace(dir)
			if err != nil {
				t.Fatal(err)
			}

			engine.EnsureTypeCheckedPackage(ws, "")

			rr, err := analyzers.Run(ws, nilnil.Analyzer, "")
			if err != nil {
				t.Fatal(err)
			}

			if len(rr.Diagnostics) != 1 {
				t.Errorf("got %d findings, want 1: %v", len(rr.Diagnostics), rr.Result)
			}
		})
	}
}

func TestRun_ReadFileServesTheBufferOfAnIgnoredFile(t *testing.T) {
	fset := token.NewFileSet()

	astFile, err := parser.ParseFile(fset, "lib.go", "package lib\n", 0)
	if err != nil {
		t.Fatal(err)
	}

	const buffer = "//go:build ignore\n\npackage lib\n"

	pkg := &types.Package{
		Name:         "lib",
		Path:         "test/lib",
		Files:        map[string]*types.File{"lib.go": {Path: "lib.go", AST: astFile}},
		IgnoredFiles: map[string]*types.File{"gen.go": {Path: "gen.go", OriginalContent: []byte(buffer)}},
	}
	ws := &types.Workspace{Packages: map[string]*types.Package{"test/lib": pkg}, FileSet: fset}

	a := &analysis.Analyzer{
		Name: "ignored",
		Doc:  "reads the ignored files",
		Run: func(pass *analysis.Pass) (any, error) {
			if !slices.Equal(pass.IgnoredFiles, []string{"gen.go"}) {
				t.Fatalf("ignored files = %v", pass.IgnoredFiles)
			}

			content, err := pass.ReadFile("gen.go")

			return string(content), err
		},
	}

	rr, err := analyzers.Run(ws, a, "")
	if err != nil {
		t.Fatal(err)
	}

	if rr.Result != buffer {
		t.Fatalf("content = %q, want %q", rr.Result, buffer)
	}
}

type seenFact struct{}

func (*seenFact) AFact() {}

func TestRun_FactsOfPackagesWithoutGoModDoNotCollide(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"a/a.go": "package a\n\nfunc F() {}\n", "b/b.go": "package b\n\nfunc F() {}\n"})

	engine := refactor.CreateEngineWithConfig(&refactor.EngineConfig{}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	ws, err := engine.LoadWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}

	engine.EnsureTypeCheckedPackage(ws, "")

	a := &analysis.Analyzer{
		Name:      "seen",
		Doc:       "reports an F that has a fact before it exports one",
		FactTypes: []analysis.Fact{(*seenFact)(nil)},
		Run: func(pass *analysis.Pass) (any, error) {
			f := pass.Pkg.Scope().Lookup("F")
			if pass.ImportObjectFact(f, &seenFact{}) {
				pass.Reportf(f.Pos(), "has a fact already")
			}

			pass.ExportObjectFact(f, &seenFact{})

			return nil, nil //nolint:nilnil // an analyzer without a result
		},
	}

	rr, err := analyzers.Run(ws, a, "")
	if err != nil {
		t.Fatal(err)
	}

	if len(rr.Diagnostics) != 0 {
		t.Errorf("got %v, want no package to see the other's fact", rr.Diagnostics)
	}
}

// A required analyzer's result covers the files of the pass it was made for.
func TestRun_SharedResultsFollowTheFilesAnAnalyzerSees(t *testing.T) {
	ws, shared := excludedTestFilePackage(t), analyzers.NewShared()

	for _, despiteErrors := range []bool{false, true} {
		var seen int

		a := &analysis.Analyzer{
			Name:             "inspected",
			Doc:              "counts the files the inspector covers",
			RunDespiteErrors: despiteErrors,
			Requires:         []*analysis.Analyzer{inspect.Analyzer},
			Run: func(pass *analysis.Pass) (any, error) {
				in := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
				in.Preorder([]ast.Node{(*ast.File)(nil)}, func(ast.Node) { seen++ })

				return nil, nil //nolint:nilnil // an analyzer without a result
			},
		}

		_, err := analyzers.Run(ws, a, "", analyzers.WithShared(shared))
		if err != nil {
			t.Fatal(err)
		}

		want := 1
		if despiteErrors {
			want = 2
		}

		if seen != want {
			t.Errorf("despite errors %v: inspector covers %d files, want %d", despiteErrors, seen, want)
		}
	}
}

func TestRun_APackageThatFailsDoesNotCostTheOthers(t *testing.T) {
	fset := token.NewFileSet()
	ws := &types.Workspace{Packages: map[string]*types.Package{}, FileSet: fset}

	for _, name := range []string{"a", "b", "c"} {
		astFile, err := parser.ParseFile(fset, name+".go", "package "+name, 0)
		if err != nil {
			t.Fatal(err)
		}

		pkg := &types.Package{Name: name, Path: name, ImportPath: name}
		pkg.Files = map[string]*types.File{name + ".go": {Path: name + ".go", AST: astFile, Package: pkg}}
		ws.Packages[name] = pkg
	}

	failsOnB := &analysis.Analyzer{Name: "failsonb", Doc: "panics on b", Run: func(pass *analysis.Pass) (any, error) {
		if pass.Files[0].Name.Name == "b" {
			panic("boom")
		}

		pass.Reportf(pass.Files[0].Pos(), "seen")

		return "", nil
	}}

	rr, err := analyzers.Run(ws, failsOnB, "")
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("got error %v, want the panic", err)
	}

	if rr == nil || len(rr.Diagnostics) != 2 {
		t.Fatalf("got %+v, want the findings of a and c", rr)
	}
}
