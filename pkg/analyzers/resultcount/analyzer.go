// Package resultcount finds functions with too many results.
package resultcount

import (
	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/signatures"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// DefaultMax is the number of results a function may have.
const DefaultMax = 3

// Analyzer reports functions with more than DefaultMax results.
var Analyzer = NewAnalyzer(DefaultMax)

// NewAnalyzer creates an analyzer that reports functions with more than limit
// results, unless its max flag is set.
func NewAnalyzer(limit int) *analysis.Analyzer {
	a := &analysis.Analyzer{
		Name:     "resultcount",
		Doc:      "detects functions with too many results",
		Requires: []*analysis.Analyzer{suppress.Analyzer, signatures.Analyzer},
	}

	a.Flags.IntVar(&limit, "max", limit, "report functions with more results than this")

	a.Run = func(pass *analysis.Pass) (any, error) {
		own := pass.ResultOf[signatures.Analyzer].(signatures.Own)

		for _, file := range pass.Files {
			for _, d := range own[file] {
				n := d.Func.Signature().Results().Len()
				if n > limit && !suppress.At(pass, d.Name.Pos()) {
					pass.ReportRangef(d.Name, "%s has %d results, more than %d: return a struct", d, n, limit)
				}
			}
		}

		return nil, nil //nolint:nilnil // an analyzer without a result
	}

	return a
}
