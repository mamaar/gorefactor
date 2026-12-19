package mcp

import (
	"context"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/ifinit"
)

type DetectIfInitInput struct {
	Package string `json:"package,omitempty" jsonschema:"specific package to analyze"`
}

type IfInitViolationItem struct {
	File       string   `json:"file"`
	Line       int      `json:"line"`
	Column     int      `json:"column"`
	Variables  []string `json:"variables"`
	Expression string   `json:"expression"`
	Snippet    string   `json:"snippet"`
	Function   string   `json:"function"`
	Kind       string   `json:"kind"`
	IsElseIf   bool     `json:"is_else_if"`
	Skipped    bool     `json:"skipped"`
	SkipReason string   `json:"skip_reason,omitempty"`
}

type FixIfInitInput struct {
	Package string `json:"package,omitempty" jsonschema:"specific package to fix"`
	DryRun  bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

// IfInitSkippedItem describes a site the detector reported but could not
// rewrite safely (Result.Skipped == true, and therefore no SuggestedFix /
// types.Change was produced for it).
type IfInitSkippedItem struct {
	File       string `json:"file"`
	Line       int    `json:"line"`
	Function   string `json:"function"`
	Snippet    string `json:"snippet"`
	SkipReason string `json:"skip_reason"`
}

func registerDetectIfInitAssignments(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "detect_if_init_assignments",
		Description: "Detect if/switch/type-switch init assignments (both `:=` and `=`, e.g. `if x, err := f(); err != nil {}` or `if err = f(); err != nil {}`) that should be split into a separate assignment and check. Each result reports its kind, whether it's part of an else-if chain, and whether the site was skipped as unsafe to rewrite (with skip_reason); for-loop and range inits are never flagged.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DetectIfInitInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		state.GetEngine().EnsureTypeCheckedPackage(ws, in.Package)

		rr, err := analyzers.Run(ws, ifinit.Analyzer, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		var items []IfInitViolationItem

		results, ok := rr.Result.([]*ifinit.Result)
		if ok {
			items = make([]IfInitViolationItem, len(results))
			for i, v := range results {
				items[i] = IfInitViolationItem{
					File:       v.File,
					Line:       v.Line,
					Column:     v.Column,
					Variables:  v.Variables,
					Expression: v.Expression,
					Snippet:    v.Snippet,
					Function:   v.Function,
					Kind:       v.Kind,
					IsElseIf:   v.IsElseIf,
					Skipped:    v.Skipped,
					SkipReason: v.SkipReason,
				}
			}
		}

		return textResult(map[string]any{
			"violations":  items,
			"total_count": len(items),
		}), nil, nil
	})
}

func registerFixIfInitAssignments(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "fix_if_init_assignments",
		Description: "Split if/switch/type-switch init assignments into a separate assignment and check statement. Else-if inits are de-sugared into a nested block, and a `:=` is downgraded to `=` only when every declared name already exists in the same scope with an identical type, either introduced by an earlier split or an original variable whose overwritten value nothing can observe (no later read before its next write, no closure, pointer, named result or goto). A split is skipped when it would redeclare a name later in the scope, capture a later use of an outer name, or overwrite an original variable whose value is still observable. A split whose statement directly follows another starts a new paragraph, as wsl expects. The plan is type-checked before it is applied: new type errors refuse the apply and appear as `blocking_issue` in a dry run. Sites the analyzer judges unsafe to rewrite are left unmodified and reported in `skipped` rather than silently dropped; for loops and range statements are never touched. Generated files are left out and listed in `generated_files`.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in FixIfInitInput) (*mcpsdk.CallToolResult, any, error) {
		unlock := state.readLock()
		defer unlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		state.GetEngine().EnsureTypeCheckedPackage(ws, in.Package)

		rr, err := analyzers.Run(ws, ifinit.Analyzer, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		generated := generatedFilesIn(ws, in.Package)

		var skipped []IfInitSkippedItem

		results, ok := rr.Result.([]*ifinit.Result)
		if ok {
			for _, v := range results {
				if !v.Skipped {
					continue
				}

				skipped = append(skipped, IfInitSkippedItem{
					File:       v.File,
					Line:       v.Line,
					Function:   v.Function,
					Snippet:    v.Snippet,
					SkipReason: v.SkipReason,
				})
			}
		}

		changes := analyzers.FillOldText(ws, analyzers.DiagnosticsToChanges(ws.FileSet, rr.Diagnostics))
		if len(changes) == 0 {
			message := "No if-init assignment violations found"
			if len(skipped) > 0 {
				message = "All if-init assignment sites found were skipped as unsafe to rewrite; see skipped"
			}

			return textResult(map[string]any{
				"generated_files": generated,
				"files_modified":  []string{},
				"changes_count":   0,
				"skipped":         skipped,
				"skipped_count":   len(skipped),
				"message":         message,
			}), nil, nil
		}

		result, err := executeVerified(state, ws, changes, "Fix if-init assignments", in.DryRun, unlock)
		if err != nil {
			return errResult(err), nil, nil
		}

		out := map[string]any{
			"generated_files": generated,
			"files_modified":  result.ModifiedFiles,
			"changes_count":   result.ChangeCount,
			"skipped":         skipped,
			"skipped_count":   len(skipped),
		}

		return textResult(withDryRun(out, result)), nil, nil
	})
}
