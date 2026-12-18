package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/adjacentliterals"
)

// --- detect_adjacent_string_literals / fix_adjacent_string_literals ---

type DetectAdjacentStringLiteralsInput struct {
	Package string `json:"package,omitempty" jsonschema:"specific package to analyze"`
}

type FixAdjacentStringLiteralsInput struct {
	Package string `json:"package,omitempty" jsonschema:"specific package to fix"`
	DryRun  bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

func registerAdjacentLiteralsTools(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "detect_adjacent_string_literals",
		Description: "Detect string literals concatenated on one line, such as `\"a\"+\"b\"` or `x+\"a\"+\"b\"`, that one literal could spell. " +
			"Literals on different lines or with a comment between them are taken to be split on purpose, and constants are left alone.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DetectAdjacentStringLiteralsInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		rr, err := analyzers.Run(ws, adjacentliterals.Analyzer, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		items := adjacentLiterals(rr)

		return textResult(map[string]any{"violations": items, "total_count": len(items)}), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "fix_adjacent_string_literals",
		Description: "Join the string literals detect_adjacent_string_literals finds into one of the same value. " +
			"A raw and an interpreted literal become a raw one when the interpreted one has no escapes, else an interpreted one.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in FixAdjacentStringLiteralsInput) (*mcpsdk.CallToolResult, any, error) {
		out, err := fixAdjacentLiterals(state, in)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(out), nil, nil
	})
}

func fixAdjacentLiterals(state *MCPServer, in FixAdjacentStringLiteralsInput) (map[string]any, error) {
	state.RLock()

	ws, err := state.GetWorkspace()
	if err != nil {
		state.RUnlock()
		return nil, err
	}

	rr, err := analyzers.Run(ws, adjacentliterals.Analyzer, in.Package)
	if err != nil {
		state.RUnlock()
		return nil, fmt.Errorf("fix adjacent string literals: %w", err)
	}

	out := map[string]any{"generated_files": generatedFilesIn(ws, in.Package), "fixed": adjacentLiterals(rr)}

	changes := analyzers.FillOldText(ws, analyzers.DiagnosticsToChanges(ws.FileSet, rr.Diagnostics))
	if len(changes) == 0 {
		state.RUnlock()

		out["files_modified"], out["changes_count"] = []string{}, 0
		out["message"] = "No adjacent string literals found"

		return out, nil
	}

	result, err := executePlanWithUnlock(state, analyzers.ChangesToPlan(changes), "Join adjacent string literals", in.DryRun)
	if err != nil {
		return nil, err
	}

	out["files_modified"], out["changes_count"] = result.ModifiedFiles, result.ChangeCount

	return withDryRun(out, result), nil
}

// adjacentLiterals returns the findings of rr, never nil.
func adjacentLiterals(rr *analyzers.RunResult) []adjacentliterals.Result {
	results, _ := rr.Result.([]adjacentliterals.Result)
	return append([]adjacentliterals.Result{}, results...)
}
