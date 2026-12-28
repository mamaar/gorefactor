package navigation

import (
	"context"
	"slices"

	goanalysis "golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/fixes"
	"github.com/mamaar/gorefactor/pkg/types"
)

// Fix is a change that an analyzer suggests in answer to a finding.
type Fix struct {
	Finding Diagnostic
	Title   string
	Changes []types.Change
}

// fixedByAll names the analyzers whose fixes may be applied unasked: they leave
// what the code does as it is, and delete nothing the author may be about to
// use. The fixes of the others are only offered one by one.
var fixedByAll = map[string]bool{
	"adjacentliterals": true,
	"booleanbranch":    true,
	"boolsimplify":     true,
	"composites":       true,
	"deepifelse":       true,
	"earlyreturn":      true,
	"ifinit":           true,
	"receivername":     true,
	"switchchain":      true,
}

// Fixes returns each fix suggested for the findings that wanted accepts. They
// are not verified: see VerifyFix.
func (a *Analysis) Fixes(wanted func(Diagnostic) bool) []Fix {
	var out []Fix

	for i, r := range a.reports {
		if !wanted(a.Diagnostics[i]) {
			continue
		}

		for _, suggested := range r.found.SuggestedFixes {
			d := alone(r.found, suggested)
			fixes.WidenDeletions(a.view.Workspace, []goanalysis.Diagnostic{d})

			changes := analyzers.DiagnosticsToChanges(a.view.Workspace.FileSet, []goanalysis.Diagnostic{d})
			if len(changes) > 0 {
				out = append(out, Fix{Finding: a.Diagnostics[i], Title: suggested.Message, Changes: changes})
			}
		}
	}

	return out
}

// VerifyFix returns changes with the imports they leave unused removed, or why
// they must not be made to v: the result would not type-check.
func VerifyFix(v *analysis.View, changes []types.Change) (verified []types.Change, blocker string) {
	verified, res := fixes.Verify(v.Workspace, v.Parser.Importer(), slices.Clone(changes))

	return verified, res.Blocker()
}

// FixAll returns the verified changes of all fixes in the file at path that can
// be made together without a choice: see fixedByAll. A fix that overlaps one
// before it is left out, as is one of a finding with several.
func (a *Analysis) FixAll(ctx context.Context, path string) ([]types.Change, error) {
	ws := a.view.Workspace

	var picked []reported

	var diags []goanalysis.Diagnostic

	for _, r := range a.reports {
		if !fixedByAll[r.analyzer] || len(r.found.SuggestedFixes) != 1 {
			continue
		}

		suggested := r.found.SuggestedFixes[0]
		elsewhere := slices.ContainsFunc(suggested.TextEdits, func(e goanalysis.TextEdit) bool {
			return ws.FileSet.PositionFor(e.Pos, false).Filename != path
		})

		if !elsewhere {
			d := alone(r.found, suggested)
			picked = append(picked, reported{r.analyzer, d})
			diags = append(diags, d)
		}
	}

	if len(picked) == 0 {
		return nil, ctx.Err()
	}

	// Before selecting, so that overlaps are judged on the edits that apply.
	fixes.WidenDeletions(ws, diags)

	selection := fixes.New(ws)
	for i, p := range picked {
		selection.Add(p.analyzer, diags[i:i+1])
	}

	err := ctx.Err()
	if err != nil {
		return nil, err
	}

	return selection.Verified(a.view.Parser.Importer()), nil
}

// alone is d with only the fix suggested, whose edits are its own to change.
func alone(d goanalysis.Diagnostic, suggested goanalysis.SuggestedFix) goanalysis.Diagnostic {
	suggested.TextEdits = slices.Clone(suggested.TextEdits)
	d.SuggestedFixes = []goanalysis.SuggestedFix{suggested}

	return d
}
