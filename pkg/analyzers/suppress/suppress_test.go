package suppress_test

import (
	"go/ast"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// probe reports every function and function literal.
var probe = &analysis.Analyzer{
	Name:     "probe",
	Doc:      "reports functions",
	Requires: []*analysis.Analyzer{suppress.Analyzer},
	Run: func(pass *analysis.Pass) (any, error) {
		for _, file := range pass.Files {
			ast.Inspect(file, func(n ast.Node) bool {
				switch n.(type) {
				case *ast.FuncDecl, *ast.FuncLit:
					if !suppress.At(pass, n.Pos()) {
						pass.ReportRangef(n, "finding")
					}
				}

				return true
			})
		}

		return nil, nil //nolint:nilnil // the probe has no result
	},
}

func TestGroupedAnalyzerHonoursItsOwnNameAndTheGroups(t *testing.T) {
	bare := *probe
	bare.Requires = nil
	bare.Run = func(pass *analysis.Pass) (any, error) {
		for _, file := range pass.Files {
			for _, decl := range file.Decls {
				pass.ReportRangef(decl, "finding")
			}
		}

		return nil, nil //nolint:nilnil // the probe has no result
	}

	grouped := suppress.Group("family", &bare)
	analysistest.Run(t, analysistest.TestData(), grouped[0], "group")

	if got := suppress.GroupOf(grouped[0]); got != "family" {
		t.Errorf("group = %q, want family", got)
	}
}

func TestFindingsTheSourceOptsOutOfAreSuppressed(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), probe, "a")
}
