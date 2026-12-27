package mcp

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/types"
)

func TestRunLint_AFailingAnalyzerIsReportedBesideTheFindings(t *testing.T) {
	fset := token.NewFileSet()

	file, err := parser.ParseFile(fset, "a.go", "package a", 0)
	if err != nil {
		t.Fatal(err)
	}

	pkg := &types.Package{Name: "a", Path: "a", ImportPath: "a"}
	pkg.Files = map[string]*types.File{"a.go": {Path: "a.go", AST: file, Package: pkg}}
	ws := &types.Workspace{Packages: map[string]*types.Package{"a": pkg}, FileSet: fset}

	panics := &analysis.Analyzer{Name: "panics", Doc: "panics", Run: func(*analysis.Pass) (any, error) { panic("boom") }}
	reports := &analysis.Analyzer{Name: "reports", Doc: "reports", Run: func(pass *analysis.Pass) (any, error) {
		pass.Reportf(pass.Files[0].Pos(), "seen")
		return "", nil
	}}

	findings, _, failures, err := runLint(ws, nil, []*analysis.Analyzer{panics, reports}, "")
	if err != nil {
		t.Fatal(err)
	}

	if len(findings) != 1 || len(failures) != 1 || !strings.Contains(failures[0], "boom") {
		t.Errorf("findings %v, failures %q", findings, failures)
	}
}
