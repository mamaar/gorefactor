// Package paramcount finds functions with too many parameters.
package paramcount

import (
	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/signatures"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// DefaultMax is the number of parameters a function may have.
const DefaultMax = 5

// Analyzer reports functions with more than DefaultMax parameters.
var Analyzer = NewAnalyzer(DefaultMax)

// NewAnalyzer creates an analyzer that reports functions with more than limit
// parameters, unless its max flag is set.
func NewAnalyzer(limit int) *analysis.Analyzer {
	a := &analysis.Analyzer{
		Name:     "paramcount",
		Doc:      "detects functions with too many parameters",
		Requires: []*analysis.Analyzer{suppress.Analyzer, signatures.Analyzer},
	}

	a.Flags.IntVar(&limit, "max", limit, "report functions with more parameters than this")

	a.Run = func(pass *analysis.Pass) (any, error) {
		own := pass.ResultOf[signatures.Analyzer].(signatures.Own)

		for _, file := range pass.Files {
			for _, d := range own[file] {
				n := d.Func.Signature().Params().Len()
				if n > limit && !suppress.At(pass, d.Name.Pos()) {
					pass.ReportRangef(d.Name, "%s has %d parameters, more than %d: group them in a struct", d, n, limit)
				}
			}
		}

		return nil, nil //nolint:nilnil // an analyzer without a result
	}

	return a
}
