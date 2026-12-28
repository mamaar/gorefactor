package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/writeonly"
	"github.com/mamaar/gorefactor/pkg/fixes"
	"github.com/mamaar/gorefactor/pkg/types"
)

// --- detect_write_only_locals / fix_write_only_locals ---

type DetectWriteOnlyLocalsInput struct {
	Package string `json:"package,omitempty" jsonschema:"specific package to analyze"`
}

type FixWriteOnlyLocalsInput struct {
	Package string `json:"package,omitempty" jsonschema:"specific package to fix"`
	DryRun  bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

func registerWriteOnlyLocalsTools(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "detect_write_only_locals",
		Description: "Detect local variables that are only written: assigned, incremented, appended to, filled as a map that nothing else holds, or given struct fields, and never read. " +
			"A write to a slice element, through a pointer, into a map from elsewhere or an append that may write into another slice's array counts as a read, as it is visible elsewhere. " +
			"Each finding says whether fix_write_only_locals can delete the variable (`fixable`) and, when not, why (`reason`): " +
			"a write that calls a function, receives from a channel or could panic (index, dereference, division, shift, type assertion, interface comparison, slice-to-array conversion, a make of a size that may panic: negative, too large, or a length above the capacity) is kept, as are writes in the init or post of a statement or under a label. A variable declared in such a place is listed too.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DetectWriteOnlyLocalsInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		state.GetEngine().EnsureTypeCheckedPackage(ws, in.Package)

		rr, err := analyzers.Run(ws, writeonly.Analyzer, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		items := writeOnlyLocals(rr)

		return textResult(map[string]any{"violations": items, "total_count": len(items)}), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "fix_write_only_locals",
		Description: "Delete the variables detect_write_only_locals marks fixable, with their declarations and every write, and the variables only those writes read. " +
			"A variable that is one of several on the left of an assignment becomes `_`, and `:=` becomes `=` when nothing new is left; an `if` left with an empty body goes when its condition has no effects. " +
			"A variable whose removal would leave another unused (a range variable, say) stays and is listed under `skipped`. " +
			"Imports the deletion leaves unused are removed, and every fix is type-checked before it is applied; one that does not type-check is listed under `skipped` with the error. Generated files are left out and listed in `generated_files`.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in FixWriteOnlyLocalsInput) (*mcpsdk.CallToolResult, any, error) {
		out, err := fixWriteOnlyLocals(state, in)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(out), nil, nil
	})
}

func fixWriteOnlyLocals(state *MCPServer, in FixWriteOnlyLocalsInput) (map[string]any, error) {
	unlock := state.readLock()
	defer unlock()

	ws, err := state.GetWorkspace()
	if err != nil {
		return nil, err
	}

	state.GetEngine().EnsureTypeCheckedPackage(ws, in.Package)

	rr, err := analyzers.Run(ws, writeonly.Analyzer, in.Package)
	if err != nil {
		return nil, fmt.Errorf("fix write-only locals: %w", err)
	}

	found := writeOnlyLocals(rr)

	fixes.WidenDeletions(ws, rr.Diagnostics)

	sel := fixes.New(ws)
	sel.Add(writeonly.Analyzer.Name, rr.Diagnostics)
	changes := sel.Verified(state.GetEngine().Importer(ws))

	fixed, skipped := splitWriteOnly(ws, sel, rr.Diagnostics, found)

	out := map[string]any{
		"generated_files": generatedFilesIn(ws, in.Package),
		"fixed":           fixed, "skipped": skipped, "skipped_count": len(skipped),
	}

	if len(changes) == 0 {
		out["files_modified"], out["changes_count"] = []string{}, 0
		out["message"] = "No write-only locals to delete"

		return out, nil
	}

	unlock()

	result, err := executePlan(state, analyzers.ChangesToPlan(changes), "Delete write-only locals", in.DryRun)
	if err != nil {
		return nil, err
	}

	out["files_modified"], out["changes_count"] = result.ModifiedFiles, result.ChangeCount

	return withDryRun(out, result), nil
}

// splitWriteOnly sorts the findings into those whose fix is applied and the
// rest, which carry the reason they stay. A refused fix refuses its group.
func splitWriteOnly(ws *types.Workspace, sel *fixes.Selection, diags []analysis.Diagnostic, found []writeonly.Result) (fixed, skipped []writeonly.Result) {
	groups := make(map[GoFixItem]string)

	for _, d := range diags {
		pos := ws.FileSet.PositionFor(d.Pos, false)
		for _, r := range found {
			if r.File == pos.Filename && r.Line == pos.Line && r.Column == pos.Column {
				groups[GoFixItem{Analyzer: writeonly.Analyzer.Name, File: sel.Relative(pos.Filename), Line: pos.Line, Message: d.Message}] = r.Group
			}
		}
	}

	refused := make(map[string]string)
	for _, sk := range sel.Skipped {
		refused[groups[sk.Item]] = sk.Reason
	}

	fixed, skipped = []writeonly.Result{}, []writeonly.Result{}

	for _, r := range found {
		reason, bad := refused[r.Group]

		switch {
		case !r.Fixable:
			skipped = append(skipped, r)
		case bad:
			r.Fixable, r.Reason = false, reason
			skipped = append(skipped, r)
		default:
			fixed = append(fixed, r)
		}
	}

	return fixed, skipped
}

// writeOnlyLocals returns the findings of rr, never nil.
func writeOnlyLocals(rr *analyzers.RunResult) []writeonly.Result {
	results, _ := rr.Result.([]writeonly.Result)
	return append([]writeonly.Result{}, results...)
}
