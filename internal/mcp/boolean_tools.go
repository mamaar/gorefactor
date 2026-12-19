package mcp

import (
	"context"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	goanalysis "golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/booleanbranch"
	"github.com/mamaar/gorefactor/pkg/analyzers/boolsimplify"
	"github.com/mamaar/gorefactor/pkg/analyzers/envbool"
)

type DetectBooleanBranchingInput struct {
	Package     string `json:"package,omitempty" jsonschema:"specific package to analyze"`
	MinBranches int    `json:"min_branches,omitempty" jsonschema:"minimum number of boolean branches from the same source to trigger a violation (default 2)"`
}

type BooleanBranchingViolationItem struct {
	File             string   `json:"file"`
	Line             int      `json:"line"`
	Column           int      `json:"column"`
	Function         string   `json:"function"`
	SourceVariable   string   `json:"source_variable"`
	BooleanVariables []string `json:"boolean_variables"`
	BranchCount      int      `json:"branch_count"`
	Suggestion       string   `json:"suggestion"`
}

type FixBooleanBranchingInput struct {
	Package     string `json:"package,omitempty" jsonschema:"specific package to fix"`
	MinBranches int    `json:"min_branches,omitempty" jsonschema:"minimum number of boolean branches from the same source to fix (default 2)"`
	DryRun      bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

type BooleanBranchingUnfixableItem struct {
	File           string `json:"file"`
	Line           int    `json:"line"`
	Function       string `json:"function_name"`
	SourceVariable string `json:"source_variable"`
	Reason         string `json:"reason"`
}

type DetectRedundantNegationsInput struct {
	Package      string `json:"package,omitempty" jsonschema:"specific package to analyze"`
	MinReduction int    `json:"min_reduction,omitempty" jsonschema:"minimum number of ! operators a rewrite must remove (default 1)"`
}

type FixRedundantNegationsInput struct {
	Package      string `json:"package,omitempty" jsonschema:"specific package to fix"`
	MinReduction int    `json:"min_reduction,omitempty" jsonschema:"minimum number of ! operators a rewrite must remove (default 1)"`
	DryRun       bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

type RedundantNegationViolationItem struct {
	File            string `json:"file"`
	Line            int    `json:"line"`
	Column          int    `json:"column"`
	Function        string `json:"function_name"`
	Before          string `json:"before"`
	After           string `json:"after"`
	NegationsBefore int    `json:"negations_before"`
	NegationsAfter  int    `json:"negations_after"`
}

type DetectEnvBooleansInput struct {
	Package  string `json:"package,omitempty" jsonschema:"specific package to analyze"`
	MaxDepth int    `json:"max_depth,omitempty" jsonschema:"maximum propagation depth before flagging (default 1)"`
}

type EnvBooleanViolationItem struct {
	File             string   `json:"file"`
	Line             int      `json:"line"`
	Column           int      `json:"column"`
	Function         string   `json:"function_name"`
	ParameterName    string   `json:"parameter_name"`
	ParameterType    string   `json:"parameter_type"`
	PropagationDepth int      `json:"propagation_depth"`
	CallChain        []string `json:"call_chain"`
	SuggestedPattern string   `json:"suggested_pattern"`
	Suggestion       string   `json:"suggestion"`
}

func registerDetectBooleanBranching(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "detect_boolean_branching",
		Description: "Detect intermediate boolean variables used for branching that should be switch statements instead. E.g., `wantShapefile := accept == \"x-shapefile\"` followed by `if wantShapefile {` should be `switch accept { case \"x-shapefile\": }`.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DetectBooleanBranchingInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		minBranches := in.MinBranches
		if minBranches <= 0 {
			minBranches = 2
		}

		a := booleanbranch.NewAnalyzer(booleanbranch.WithMinBranches(minBranches))

		rr, err := analyzers.Run(ws, a, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		var items []BooleanBranchingViolationItem

		results, ok := rr.Result.([]*booleanbranch.Result)
		if ok {
			items = make([]BooleanBranchingViolationItem, len(results))
			for i, v := range results {
				items[i] = BooleanBranchingViolationItem{
					File:             v.File,
					Line:             v.Line,
					Column:           v.Column,
					Function:         v.Function,
					SourceVariable:   v.SourceVariable,
					BooleanVariables: v.BooleanVariables,
					BranchCount:      v.BranchCount,
					Suggestion:       v.Suggestion,
				}
			}
		}

		return textResult(map[string]any{
			"violations":  items,
			"total_count": len(items),
		}), nil, nil
	})
}

func registerFixBooleanBranching(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "fix_boolean_branching",
		Description: "Convert boolean-based if/else chains to switch statements. Removes intermediate boolean variables and generates clean switch cases. The plan is type-checked before it is applied: new type errors refuse the apply and appear as `blocking_issue` in a dry run. A chain whose behavior the switch could change (a `!=` comparison, a break that would leave the switch, a compared value that is a call or may change before the branches) is left alone and reported in `unfixable` with the reason.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in FixBooleanBranchingInput) (*mcpsdk.CallToolResult, any, error) {
		unlock := state.readLock()
		defer unlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		state.GetEngine().EnsureTypeCheckedPackage(ws, in.Package)

		minBranches := in.MinBranches
		if minBranches <= 0 {
			minBranches = 2
		}

		a := booleanbranch.NewAnalyzer(booleanbranch.WithMinBranches(minBranches))

		rr, err := analyzers.Run(ws, a, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		generated := generatedFilesIn(ws, in.Package)

		unfixable := []BooleanBranchingUnfixableItem{}

		results, ok := rr.Result.([]*booleanbranch.Result)
		if ok {
			for _, r := range results {
				if r.Reason == "" {
					continue
				}

				unfixable = append(unfixable, BooleanBranchingUnfixableItem{
					File:           r.File,
					Line:           r.Line,
					Function:       r.Function,
					SourceVariable: r.SourceVariable,
					Reason:         r.Reason,
				})
			}
		}

		changes := analyzers.FillOldText(ws, analyzers.DiagnosticsToChanges(ws.FileSet, rr.Diagnostics))
		if len(changes) == 0 {
			message := "No boolean branching violations found"
			if len(unfixable) > 0 {
				message = "All boolean branching found was left alone as unsafe to rewrite; see unfixable"
			}

			return textResult(map[string]any{
				"generated_files":  generated,
				"files_modified":   []string{},
				"changes_count":    0,
				"booleans_removed": []string{},
				"switch_cases":     0,
				"unfixable":        unfixable,
				"message":          message,
			}), nil, nil
		}

		// Collect fix metadata from results.
		var allBooleansRemoved []string
		totalCases := 0

		for _, fix := range booleanbranch.CollectFixResults(results) {
			allBooleansRemoved = append(allBooleansRemoved, fix.BooleansRemoved...)
			totalCases += fix.SwitchCases
		}

		result, err := executeVerified(state, ws, changes, "Fix boolean branching", in.DryRun, unlock)
		if err != nil {
			return errResult(err), nil, nil
		}

		out := map[string]any{
			"generated_files":  generated,
			"files_modified":   result.ModifiedFiles,
			"changes_count":    result.ChangeCount,
			"booleans_removed": allBooleansRemoved,
			"switch_cases":     totalCases,
			"unfixable":        unfixable,
		}

		return textResult(withDryRun(out, result)), nil, nil
	})
}

func registerDetectRedundantNegations(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "detect_redundant_negations",
		Description: "Detect negated boolean expressions that De Morgan's laws would simplify, such as `!(!a && !b)`. Only reports rewrites that strictly reduce the number of `!` operators; `!(a && b)` is left alone. Useful as a cleanup pass after any refactoring that inverts conditions.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DetectRedundantNegationsInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		// The float/NaN guard in pushNeg needs operand types to skip unsafe
		// ordering-operator flips, and type-checking is lazy.
		state.GetEngine().EnsureTypeCheckedPackage(ws, in.Package)

		a := redundantNegationsAnalyzer(in.MinReduction)

		rr, err := analyzers.Run(ws, a, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		items := redundantNegationItems(rr.Result)

		return textResult(map[string]any{
			"violations":  items,
			"total_count": len(items),
		}), nil, nil
	})
}

func registerFixRedundantNegations(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "fix_redundant_negations",
		Description: "Simplify negated boolean expressions via De Morgan's laws where doing so strictly reduces the number of `!` operators. Safe to run after any other fixer as a cleanup pass, and safe to run repeatedly. The plan is type-checked before it is applied: new type errors refuse the apply and appear as `blocking_issue` in a dry run.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in FixRedundantNegationsInput) (*mcpsdk.CallToolResult, any, error) {
		unlock := state.readLock()
		defer unlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		// The float/NaN guard in pushNeg needs operand types to skip unsafe
		// ordering-operator flips, and type-checking is lazy.
		state.GetEngine().EnsureTypeCheckedPackage(ws, in.Package)

		a := redundantNegationsAnalyzer(in.MinReduction)

		rr, err := analyzers.Run(ws, a, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		generated := generatedFilesIn(ws, in.Package)

		items := redundantNegationItems(rr.Result)

		changes := analyzers.FillOldText(ws, analyzers.DiagnosticsToChanges(ws.FileSet, rr.Diagnostics))
		if len(changes) == 0 {
			return textResult(map[string]any{
				"generated_files": generated,
				"files_modified":  []string{},
				"changes_count":   0,
				"fixed":           []RedundantNegationViolationItem{},
				"message":         "No redundant negations found",
			}), nil, nil
		}

		result, err := executeVerified(state, ws, changes, "Simplify redundant negations", in.DryRun, unlock)
		if err != nil {
			return errResult(err), nil, nil
		}

		out := map[string]any{
			"generated_files": generated,
			"files_modified":  result.ModifiedFiles,
			"changes_count":   result.ChangeCount,
			"fixed":           items,
		}

		return textResult(withDryRun(out, result)), nil, nil
	})
}

func registerDetectEnvironmentBooleans(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "detect_environment_booleans",
		Description: "Detect isProd/isTest/devMode boolean parameters passed down call stacks. These should be replaced with interface implementations or concrete values resolved at initialization time.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DetectEnvBooleansInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		maxDepth := in.MaxDepth
		if maxDepth <= 0 {
			maxDepth = 1
		}

		a := envbool.NewAnalyzer(envbool.WithMaxDepth(maxDepth))

		rr, err := analyzers.Run(ws, a, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		var items []EnvBooleanViolationItem

		results, ok := rr.Result.([]*envbool.Result)
		if ok {
			items = make([]EnvBooleanViolationItem, len(results))
			for i, v := range results {
				items[i] = EnvBooleanViolationItem{
					File:             v.File,
					Line:             v.Line,
					Column:           v.Column,
					Function:         v.Function,
					ParameterName:    v.ParameterName,
					ParameterType:    v.ParameterType,
					PropagationDepth: v.PropagationDepth,
					CallChain:        v.CallChain,
					SuggestedPattern: v.SuggestedPattern,
					Suggestion:       v.Suggestion,
				}
			}
		}

		return textResult(map[string]any{
			"violations":  items,
			"total_count": len(items),
		}), nil, nil
	})
}

// redundantNegationsAnalyzer builds a configured boolsimplify analyzer.
// minReduction <= 0 keeps the analyzer's own default (1).
func redundantNegationsAnalyzer(minReduction int) *goanalysis.Analyzer {
	var opts []boolsimplify.Option
	if minReduction > 0 {
		opts = append(opts, boolsimplify.WithMinReduction(minReduction))
	}

	return boolsimplify.NewAnalyzer(opts...)
}

// redundantNegationItems converts analyzer results into their MCP
// representation. Every boolsimplify.Result already carries a rewrite - the
// analyzer only reports a site once it has found one - so there is no
// separate fixable/unfixable split to make here, unlike earlyReturnItems.
func redundantNegationItems(result any) []RedundantNegationViolationItem {
	results, ok := result.([]*boolsimplify.Result)
	if !ok {
		return nil
	}

	items := make([]RedundantNegationViolationItem, len(results))
	for i, v := range results {
		items[i] = RedundantNegationViolationItem{
			File:            v.File,
			Line:            v.Line,
			Column:          v.Column,
			Function:        v.Function,
			Before:          v.Before,
			After:           v.After,
			NegationsBefore: v.NegationsBefore,
			NegationsAfter:  v.NegationsAfter,
		}
	}

	return items
}
