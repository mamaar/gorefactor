// Package nolintlint finds //nolint directives that are malformed or suppress
// nothing.
package nolintlint

import (
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
	"github.com/mamaar/gorefactor/pkg/analyzers/testvariant"
)

const name = "nolintlint"

var (
	leadingSpace = regexp.MustCompile(`^//\s+nolint\b`)
	wellFormed   = regexp.MustCompile(`^//\s*nolint(:\s*[\w-]+\s*(,\s*[\w-]+\s*)*)?\s*(//.*)?$`)
)

// New returns an analyzer that judges directives by the findings of analyzers,
// which all have to go through package suppress. Linters it does not know are
// left alone: another tool may run them.
func New(analyzers []*analysis.Analyzer) *analysis.Analyzer {
	known := map[string]bool{suppress.OwnAnalyzers: true}
	for _, a := range analyzers {
		known[strings.ToLower(a.Name)] = true
		known[suppress.GroupOf(a)] = true
	}

	return &analysis.Analyzer{
		Name:     name,
		Doc:      "detects malformed and unused //nolint directives",
		Requires: append(slices.Clone(analyzers), suppress.Analyzer),
		Run: func(pass *analysis.Pass) (any, error) {
			if !testvariant.Pending(pass) {
				check(pass, known)
			}

			return nil, nil //nolint:nilnil // an analyzer without a result
		},
	}
}

func check(pass *analysis.Pass, known map[string]bool) {
	data := pass.ResultOf[suppress.Analyzer].(*suppress.Data)

	for _, d := range data.Directives() {
		if slices.Contains(d.Linters, name) {
			continue
		}

		text := d.Comment.Text

		if leadingSpace.MatchString(text) {
			pass.ReportRangef(d.Comment, "directive `%s` should be written without leading space", text)
		}

		if !wellFormed.MatchString(text) {
			pass.ReportRangef(d.Comment, "directive `%s` should match `//nolint[:<comma-separated-linters>] [// <explanation>]`", text)

			continue
		}

		if d.Linters == nil && !data.Used(d, "") {
			pass.ReportRangef(d.Comment, "directive `%s` is unused", text)
		}

		for _, linter := range d.Linters {
			if known[linter] && !data.Used(d, linter) {
				pass.ReportRangef(d.Comment, "directive `%s` is unused for linter %q", text, linter)
			}
		}
	}
}
