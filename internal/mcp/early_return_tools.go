package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	goanalysis "golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/earlyreturn"
)

type DetectEarlyReturnsInput struct {
	Package      string   `json:"package,omitempty" jsonschema:"specific package to analyze"`
	MinBodyLines int      `json:"min_body_lines,omitempty" jsonschema:"minimum lines a body must span before inverting is suggested (default 3); does not apply to else_after_return"`
	Patterns     []string `json:"patterns,omitempty" jsonschema:"restrict to these patterns: guard_clause, loop_continue, else_after_return (default all)"`
}

type FixEarlyReturnsInput struct {
	Package      string   `json:"package,omitempty" jsonschema:"specific package to fix"`
	MinBodyLines int      `json:"min_body_lines,omitempty" jsonschema:"minimum lines a body must span before inverting is suggested (default 3); does not apply to else_after_return"`
	Patterns     []string `json:"patterns,omitempty" jsonschema:"restrict to these patterns: guard_clause, loop_continue, else_after_return (default all)"`
	DryRun       bool     `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

type EarlyReturnViolationItem struct {
	File       string `json:"file"`
	Line       int    `json:"line"`
	Column     int    `json:"column"`
	Function   string `json:"function_name"`
	Pattern    string `json:"pattern"`
	BodyLines  int    `json:"body_lines"`
	Fixable    bool   `json:"fixable"`
	Reason     string `json:"reason,omitempty"`
	Suggestion string `json:"suggestion"`
}

// EarlyReturnFixResult reports what the fix tool did. Fixed and Unfixable are
// derived from whether a finding actually carried a rewrite, so the counts
// describe the changes made rather than the violations seen.
type EarlyReturnFixResult struct {
	Applied        bool                       `json:"applied"`
	ChangesCount   int                        `json:"changes_count"`
	FilesModified  []string                   `json:"files_modified,omitempty"`
	Fixed          []EarlyReturnViolationItem `json:"fixed"`
	Unfixable      []EarlyReturnViolationItem `json:"unfixable,omitempty"`
	GeneratedFiles []string                   `json:"generated_files"`
	Diffs          []FileDiff                 `json:"diffs,omitempty"`
	BlockingIssue  string                     `json:"blocking_issue,omitempty"`
	Message        string                     `json:"message,omitempty"`
}

func registerDetectEarlyReturns(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "detect_early_returns",
		Description: "Detect conditionals that keep the happy path indented and could be inverted into early-return guard clauses. Covers `if cond { body }` at the end of a function (guard_clause) or of a loop body (loop_continue), and `if cond { ...; return } else { body }` (else_after_return). Reports which findings can be rewritten safely and why the rest cannot.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DetectEarlyReturnsInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		// InvertCondition only skips unsafe float comparison flips when it can
		// see operand types, and type-checking is lazy.
		state.GetEngine().EnsureTypeCheckedPackage(ws, in.Package)

		a, err := earlyReturnAnalyzer(in.MinBodyLines, in.Patterns)
		if err != nil {
			return errResult(err), nil, nil
		}

		rr, err := analyzers.Run(ws, a, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		items := earlyReturnItems(rr.Result)
		fixable := 0

		for _, item := range items {
			if item.Fixable {
				fixable++
			}
		}

		return textResult(map[string]any{
			"violations":    items,
			"total_count":   len(items),
			"fixable_count": fixable,
		}), nil, nil
	})
}

func registerFixEarlyReturns(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "fix_early_returns",
		Description: "Invert conditionals into early-return guard clauses so the happy path is no longer nested. Skips any rewrite that would redeclare or shadow a name in the scope it dedents into, require inventing return values, lose a comment in the condition or re-indent a multi-line raw string. The plan is type-checked before it is applied: new type errors refuse the apply and appear as `blocking_issue` in a dry run.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in FixEarlyReturnsInput) (*mcpsdk.CallToolResult, any, error) {
		unlock := state.readLock()
		defer unlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		// InvertCondition only skips unsafe float comparison flips when it can
		// see operand types, and type-checking is lazy.
		state.GetEngine().EnsureTypeCheckedPackage(ws, in.Package)

		a, err := earlyReturnAnalyzer(in.MinBodyLines, in.Patterns)
		if err != nil {
			return errResult(err), nil, nil
		}

		rr, err := analyzers.Run(ws, a, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		generated := generatedFilesIn(ws, in.Package)

		var fixed, unfixable []EarlyReturnViolationItem

		for _, item := range earlyReturnItems(rr.Result) {
			if item.Fixable {
				fixed = append(fixed, item)
				continue
			}

			unfixable = append(unfixable, item)
		}

		changes := analyzers.FillOldText(ws, analyzers.DiagnosticsToChanges(ws.FileSet, rr.Diagnostics))
		if len(changes) == 0 {
			return textResult(&EarlyReturnFixResult{
				GeneratedFiles: generated,
				Applied:        !in.DryRun,
				Fixed:          []EarlyReturnViolationItem{},
				Unfixable:      unfixable,
				Message:        "No rewritable early-return opportunities found",
			}), nil, nil
		}

		result, err := executeVerified(state, ws, changes, "Invert conditionals into early returns", in.DryRun, unlock)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(&EarlyReturnFixResult{
			GeneratedFiles: generated,
			Applied:        !in.DryRun,
			ChangesCount:   result.ChangeCount,
			FilesModified:  result.ModifiedFiles,
			Fixed:          fixed,
			Unfixable:      unfixable,
			Diffs:          result.Diffs,
			BlockingIssue:  result.BlockingIssue,
			Message:        result.Description,
		}), nil, nil
	})
}

// earlyReturnAnalyzer builds a configured earlyreturn analyzer, rejecting
// unknown pattern names rather than silently analysing more than was asked for.
func earlyReturnAnalyzer(minBodyLines int, patternNames []string) (*goanalysis.Analyzer, error) {
	var opts []earlyreturn.Option
	if minBodyLines > 0 {
		opts = append(opts, earlyreturn.WithMinBodyLines(minBodyLines))
	}

	if len(patternNames) > 0 {
		patterns := make([]earlyreturn.Pattern, 0, len(patternNames))
		for _, name := range patternNames {
			p, ok := earlyreturn.ParsePattern(name)
			if !ok {
				return nil, fmt.Errorf("unknown pattern %q: want one of guard_clause, loop_continue, else_after_return", name)
			}

			patterns = append(patterns, p)
		}

		opts = append(opts, earlyreturn.WithPatterns(patterns...))
	}

	return earlyreturn.NewAnalyzer(opts...), nil
}

// earlyReturnItems converts analyzer results into their MCP representation.
func earlyReturnItems(result any) []EarlyReturnViolationItem {
	results, ok := result.([]*earlyreturn.Result)
	if !ok {
		return nil
	}

	items := make([]EarlyReturnViolationItem, len(results))
	for i, v := range results {
		items[i] = EarlyReturnViolationItem{
			File:       v.File,
			Line:       v.Line,
			Column:     v.Column,
			Function:   v.Function,
			Pattern:    string(v.Pattern),
			BodyLines:  v.BodyLines,
			Fixable:    v.Fixable,
			Reason:     v.Reason,
			Suggestion: v.Suggestion,
		}
	}

	return items
}
