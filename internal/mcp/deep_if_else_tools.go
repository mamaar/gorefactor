package mcp

import (
	"context"
	"fmt"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/deepifelse"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

type DetectDeepIfElseInput struct {
	Package         string `json:"package,omitempty" jsonschema:"specific package to analyze"`
	MaxNestingDepth int    `json:"max_nesting_depth,omitempty" jsonschema:"maximum acceptable nesting depth (default 2)"`
	MinElseLines    int    `json:"min_else_lines,omitempty" jsonschema:"minimum lines in else to trigger detection (default 3)"`
}

type DeepIfElseViolationItem struct {
	File                       string `json:"file"`
	Line                       int    `json:"line"`
	Column                     int    `json:"column"`
	Function                   string `json:"function_name"`
	NestingDepth               int    `json:"nesting_depth"`
	HappyPathDepth             int    `json:"happy_path_depth"`
	ErrorBranches              int    `json:"error_branches"`
	ComplexityReductionPercent int    `json:"complexity_reduction_estimate"`
	Suggestion                 string `json:"suggestion"`
	// Fixable reports whether fix_deep_if_else_chains would actually rewrite
	// this chain. Detection is broader than rewriting, so a violation with
	// fixable=false needs to be flattened by hand.
	Fixable bool   `json:"fixable"`
	Reason  string `json:"reason,omitempty"`
}

// DeepIfElseUnfixableItem is a detected chain the fixer left alone, with the
// reason it could not be rewritten.
type DeepIfElseUnfixableItem struct {
	File         string `json:"file"`
	Line         int    `json:"line"`
	Function     string `json:"function_name"`
	NestingDepth int    `json:"nesting_depth"`
	Reason       string `json:"reason"`
}

type FixDeepIfElseInput struct {
	Package         string `json:"package,omitempty" jsonschema:"specific package to fix"`
	MaxNestingDepth int    `json:"max_nesting_depth,omitempty" jsonschema:"maximum acceptable nesting depth (default 2)"`
	MinElseLines    int    `json:"min_else_lines,omitempty" jsonschema:"minimum lines in else to trigger fix (default 3)"`
	DryRun          bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

func registerDetectDeepIfElseChains(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "detect_deep_if_else_chains",
		Description: "Detect nested if-else chains that should use early returns (guard clauses). Reports nesting depth, happy path depth, error branch count, and complexity reduction estimate. `fixable` means fix_deep_if_else_chains would produce some rewrite for this chain, not that it flattens all the way to depth 0 — check `reason` for whether (and why) the rewrite would still leave some nesting behind.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DetectDeepIfElseInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		// InvertCondition only skips unsafe float comparison flips when it can
		// see operand types, and type-checking is lazy.
		state.GetEngine().EnsureTypeCheckedPackage(ws, in.Package)

		maxNesting := in.MaxNestingDepth
		if maxNesting <= 0 {
			maxNesting = 2
		}

		minElseLines := in.MinElseLines
		if minElseLines <= 0 {
			minElseLines = 3
		}

		a := deepifelse.NewAnalyzer(
			deepifelse.WithMaxNesting(maxNesting),
			deepifelse.WithMinElseLines(minElseLines),
		)

		rr, err := analyzers.Run(ws, a, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		var items []DeepIfElseViolationItem

		results, ok := rr.Result.([]*deepifelse.Result)
		if ok {
			items = make([]DeepIfElseViolationItem, len(results))
			for i, v := range results {
				items[i] = DeepIfElseViolationItem{
					File:                       v.File,
					Line:                       v.Line,
					Column:                     v.Column,
					Function:                   v.Function,
					NestingDepth:               v.NestingDepth,
					HappyPathDepth:             v.HappyPathDepth,
					ErrorBranches:              v.ErrorBranches,
					ComplexityReductionPercent: v.ComplexityReductionPercent,
					Suggestion:                 v.Suggestion,
					Fixable:                    v.Fixable,
					Reason:                     v.Reason,
				}
			}
		}

		return textResult(map[string]any{
			"violations":  items,
			"total_count": len(items),
		}), nil, nil
	})
}

func registerFixDeepIfElseChains(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "fix_deep_if_else_chains",
		Description: "Flatten deep if/else-if/else chains into early returns. Drops the `else` after any branch that hands control away (return, continue, break, panic, ...), and inverts the chain's last condition into a guard clause when that pays off. Each rewrite is verified against go/types before being applied; one that would not type-check is left alone and reported in `unfixable` with the type error as the reason, and a chain flattened only partway is reported in `partial` with the reason flattening stopped there. Does not hoist an `if init; cond` header — run fix_if_init_assignments first on chains that declare variables in their if headers, then run this.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in FixDeepIfElseInput) (*mcpsdk.CallToolResult, any, error) {
		unlock := state.readLock()
		defer unlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		// InvertCondition only skips unsafe float comparison flips when it can
		// see operand types, and type-checking is lazy.
		state.GetEngine().EnsureTypeCheckedPackage(ws, in.Package)

		maxNesting := in.MaxNestingDepth
		if maxNesting <= 0 {
			maxNesting = 2
		}

		minElseLines := in.MinElseLines
		if minElseLines <= 0 {
			minElseLines = 3
		}

		a := deepifelse.NewAnalyzer(
			deepifelse.WithMaxNesting(maxNesting),
			deepifelse.WithMinElseLines(minElseLines),
		)

		rr, err := analyzers.Run(ws, a, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		generated := generatedFilesIn(ws, in.Package)

		// Only chains that actually carried a rewrite count as fixed. The
		// detector fires on any chain past the depth threshold, but the
		// rewriter handles a narrower shape, so the two sets differ.
		//
		// results and rr.Diagnostics are produced in lockstep, one diagnostic
		// per result, in the same order, both within a single package
		// (makeRun reports then appends for every chain it visits) and across
		// packages (Run concatenates both slices per package in the same
		// order) — see deepifelse.walker.tryChain. Filtering both to their
		// Fixable/has-a-fix subsequence therefore keeps them aligned index for
		// index, which is what lets fixableResults[i] below be paired with
		// changes[i].
		var unfixable []DeepIfElseUnfixableItem
		var fixableResults []*deepifelse.Result

		results, ok := rr.Result.([]*deepifelse.Result)
		if ok {
			for _, r := range results {
				if !r.Fixable {
					unfixable = append(unfixable, DeepIfElseUnfixableItem{
						File:         r.File,
						Line:         r.Line,
						Function:     r.Function,
						NestingDepth: r.NestingDepth,
						Reason:       r.Reason,
					})

					continue
				}

				fixableResults = append(fixableResults, r)
			}
		}

		changes := analyzers.FillOldText(ws, analyzers.DiagnosticsToChanges(ws.FileSet, rr.Diagnostics))
		if len(changes) == 0 {
			message := "No deep if-else chain violations found"
			if len(unfixable) > 0 {
				message = fmt.Sprintf("Found %d deep if-else chain(s), none of a shape this fixer can rewrite", len(unfixable))
			}

			return textResult(map[string]any{
				"generated_files": generated,
				"files_modified":  []string{},
				"changes_count":   0,
				"functions_fixed": []string{},
				"early_returns":   0,
				"unfixable":       unfixable,
				"partial":         []DeepIfElseUnfixableItem{},
				"message":         message,
			}), nil, nil
		}

		if len(changes) != len(fixableResults) {
			// Should not happen (see the invariant above); refuse rather than
			// guess which change belongs to which finding.
			state.logger.Error("fix_deep_if_else_chains: diagnostics/results count mismatch, refusing to apply",
				"changes", len(changes), "fixable_results", len(fixableResults))

			return errResult(fmt.Errorf("internal error: could not correlate %d rewrite(s) with %d fixable finding(s)", len(changes), len(fixableResults))), nil, nil
		}

		// Every rewrite this fixer proposes is verified against go/types
		// before it is applied, since the rewriter dedents blocks into
		// enclosing scopes and the only other pre-apply check
		// (Validator.validateCompilation) merely parses the new text for
		// syntax. The importer must be the one that type-checked ws — see
		// VerifyPlanTypesWithImporter's doc comment — which is why
		// EnsureTypeCheckedPackage above and this share state.GetEngine().
		importer := state.GetEngine().Importer(ws)
		plan := analyzers.ChangesToPlan(changes)
		verification := refactor.VerifyPlanTypesWithImporter(ws, plan, importer)

		if verification.Skipped != "" {
			// TypeCheckResult.OK() says nothing about skipped packages, so an
			// unverified plan must not be treated as clean. Nothing is
			// applied; the caller is told why.
			return textResult(map[string]any{
				"generated_files": generated,
				"files_modified":  []string{},
				"changes_count":   0,
				"functions_fixed": []string{},
				"early_returns":   0,
				"unfixable":       unfixable,
				"partial":         []DeepIfElseUnfixableItem{},
				"message": fmt.Sprintf(
					"Found %d rewrite(s) but could not verify them against go/types, so nothing was applied: %s",
					len(changes), verification.Skipped),
			}), nil, nil
		}

		var appliedResults []*deepifelse.Result
		var appliedChanges []types.Change

		if verification.OK() {
			appliedResults = fixableResults
			appliedChanges = changes
		} else {
			// The plan as a whole would not type-check. Re-verify each
			// rewrite on its own so the ones that are actually safe still get
			// applied, instead of refusing the entire batch over one bad
			// chain.
			for i, c := range changes {
				r := fixableResults[i]

				single := refactor.VerifyPlanTypesWithImporter(ws, analyzers.ChangesToPlan([]types.Change{c}), importer)
				switch {
				case single.Skipped != "":
					unfixable = append(unfixable, DeepIfElseUnfixableItem{
						File: r.File, Line: r.Line, Function: r.Function, NestingDepth: r.NestingDepth,
						Reason: fmt.Sprintf("could not verify this rewrite against go/types: %s", single.Skipped),
					})
				case !single.OK():
					unfixable = append(unfixable, DeepIfElseUnfixableItem{
						File: r.File, Line: r.Line, Function: r.Function, NestingDepth: r.NestingDepth,
						Reason: fmt.Sprintf("applying this rewrite would not type-check: %s", strings.Join(single.NewErrors, "; ")),
					})
				default:
					appliedResults = append(appliedResults, r)
					appliedChanges = append(appliedChanges, c)
				}
			}
		}

		if len(appliedChanges) == 0 {
			return textResult(map[string]any{
				"generated_files": generated,
				"files_modified":  []string{},
				"changes_count":   0,
				"functions_fixed": []string{},
				"early_returns":   0,
				"unfixable":       unfixable,
				"partial":         []DeepIfElseUnfixableItem{},
				"message":         fmt.Sprintf("Found %d deep if-else chain(s), none of a shape this fixer could safely apply", len(unfixable)),
			}), nil, nil
		}

		// functions_fixed/early_returns/partial only ever describe what was
		// actually applied: a fixable finding dropped above for failing
		// verification is reported in unfixable, not counted here.
		var functionsFixed []string
		var partial []DeepIfElseUnfixableItem
		totalEarlyReturns := 0

		for _, r := range appliedResults {
			functionsFixed = append(functionsFixed, r.Function)

			totalEarlyReturns += r.EarlyReturns
			if r.Reason == "" {
				continue
			}

			partial = append(partial, DeepIfElseUnfixableItem{
				File:         r.File,
				Line:         r.Line,
				Function:     r.Function,
				NestingDepth: r.NestingDepth,
				Reason:       r.Reason,
			})
		}

		plan = analyzers.ChangesToPlan(appliedChanges)

		unlock()

		result, err := executePlan(state, plan, "Fix deep if-else chains", in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		out := map[string]any{
			"generated_files": generated,
			"files_modified":  result.ModifiedFiles,
			"changes_count":   result.ChangeCount,
			"functions_fixed": functionsFixed,
			"early_returns":   totalEarlyReturns,
			"unfixable":       unfixable,
			"partial":         partial,
		}

		return textResult(withDryRun(out, result)), nil, nil
	})
}
