// Package wastedassign finds assignments whose value is thrown away.
package wastedassign

import (
	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/deadstore"
)

// Analyzer reports assignments to a local variable that nothing reads, saying
// whether another assignment replaces the value.
var Analyzer = &analysis.Analyzer{
	Name:     "wastedassign",
	Doc:      "detects wasted assignments",
	Requires: []*analysis.Analyzer{deadstore.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, s := range pass.ResultOf[deadstore.Analyzer].([]deadstore.Store) {
		fate := "never used afterwards"
		if s.Overwritten {
			fate = "reassigned without using the value"
		}

		pass.Reportf(s.Name.Pos(), "assigned to %s, but %s", s.Name.Name, fate)
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}
