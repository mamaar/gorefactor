package nolintlint_test

import (
	"go/ast"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/nolintlint"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// probes report every function whose name starts with bad, one alone and one
// in the group family.
func probes() []*analysis.Analyzer {
	run := func(pass *analysis.Pass) (any, error) {
		for _, file := range pass.Files {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if ok && strings.HasPrefix(fn.Name.Name, "bad") {
					pass.ReportRangef(fn, "finding")
				}
			}
		}

		return nil, nil //nolint:nilnil // the probe has no result
	}

	return append(
		suppress.Group("probe", &analysis.Analyzer{Name: "probe", Doc: "probe", Run: run}),
		suppress.Group("family", &analysis.Analyzer{Name: "member", Doc: "member", Run: run})...,
	)
}

func TestReportsMalformedAndUnusedDirectives(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), nolintlint.New(probes()), "a")
}
