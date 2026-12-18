package filedata_test

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/filedata"
)

func TestContentIsReadThroughTheDriverDespiteLineDirectives(t *testing.T) {
	dir := analysistest.TestData()

	want, err := os.ReadFile(filepath.Join(dir, "src", "a", "a.go"))
	if err != nil {
		t.Fatal(err)
	}

	for _, r := range analysistest.Run(t, dir, filedata.Analyzer, "a") {
		got := r.Action.Result.(*filedata.Data).Content[r.Action.Package.Syntax[0]]
		if string(got) != string(want) {
			t.Errorf("content = %q, want %q", got, want)
		}
	}
}

func TestReadErrorFailsTheAnalysis(t *testing.T) {
	fset := token.NewFileSet()

	file, err := parser.ParseFile(fset, "a.go", "package a\n", 0)
	if err != nil {
		t.Fatal(err)
	}

	unreadable := errors.New("unreadable")

	_, err = filedata.Analyzer.Run(&analysis.Pass{
		Fset:     fset,
		Files:    []*ast.File{file},
		ReadFile: func(string) ([]byte, error) { return nil, unreadable },
	})
	if !errors.Is(err, unreadable) {
		t.Fatalf("err = %v, want %v", err, unreadable)
	}
}
