// Package ineffassign finds assignments whose value is never used.
package ineffassign

import (
	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/deadstore"
)

// Analyzer reports assignments to a local variable that nothing reads, except
// for a ":=" of a zero literal or nil, which only names the variable's type.
var Analyzer = &analysis.Analyzer{
	Name:     "ineffassign",
	Doc:      "detects assignments whose value is never used",
	Requires: []*analysis.Analyzer{deadstore.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, s := range pass.ResultOf[deadstore.Analyzer].([]deadstore.Store) {
		if !s.ZeroDefine {
			pass.Reportf(s.Name.Pos(), "ineffectual assignment to %s", s.Name.Name)
		}
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}
