package suppress

import (
	"fmt"
	"slices"

	"golang.org/x/tools/go/analysis"
)

// groups maps the analyzers Group returned to their group. Only package
// initialization writes it.
var groups = make(map[*analysis.Analyzer]string)

// aliases holds what Alias was told. Only package initialization writes it.
var aliases = make(map[*analysis.Analyzer][]string)

// Alias lets a directive name these too for the findings of a: of the checks
// that would report the same, which a does in their place.
func Alias(a *analysis.Analyzer, names ...string) {
	aliases[a] = append(aliases[a], names...)
}

// Group returns copies of analyzers that know nothing of //nolint. The copies
// leave out what a directive naming the group or the analyzer covers, and
// generated files, and end each message with both names.
func Group(name string, analyzers ...*analysis.Analyzer) []*analysis.Analyzer {
	grouped := make([]*analysis.Analyzer, len(analyzers))

	for i, a := range analyzers {
		label := name
		if a.Name != name {
			label += " " + a.Name
		}

		c := *a
		c.Requires = append(slices.Clone(a.Requires), Analyzer)
		c.Run = func(pass *analysis.Pass) (any, error) {
			filtered := *pass
			filtered.Report = func(d analysis.Diagnostic) {
				if !at(pass, d.Pos, append([]string{name, a.Name}, aliases[a]...)...) {
					d.Message = fmt.Sprintf("%s (%s)", d.Message, label)
					pass.Report(d)
				}
			}

			return a.Run(&filtered)
		}

		groups[&c] = name
		grouped[i] = &c
	}

	return grouped
}

// GroupOf returns the group of an analyzer that Group returned, else "".
func GroupOf(a *analysis.Analyzer) string {
	return groups[a]
}
