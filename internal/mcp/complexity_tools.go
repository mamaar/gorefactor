package mcp

import (
	"cmp"
	"context"
	"slices"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/complexity"
)

type ComplexityInput struct {
	Package       string `json:"package,omitempty" jsonschema:"package path to analyze (empty for entire workspace)"`
	MinComplexity int    `json:"min_complexity,omitempty" jsonschema:"minimum cyclomatic complexity threshold (default 10)"`
}

type ComplexityResultItem struct {
	Function             string `json:"function"`
	File                 string `json:"file"`
	Line                 int    `json:"line"`
	CyclomaticComplexity int    `json:"cyclomatic_complexity"`
	CognitiveComplexity  int    `json:"cognitive_complexity"`
	LinesOfCode          int    `json:"lines_of_code"`
	Parameters           int    `json:"parameters"`
	MaxNestingDepth      int    `json:"max_nesting_depth"`
	Level                string `json:"level"`
}

func registerComplexity(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "complexity",
		Description: "Analyze cyclomatic and cognitive complexity of functions. Returns functions exceeding the threshold, highest cyclomatic complexity first.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in ComplexityInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		minC := in.MinComplexity
		if minC <= 0 {
			minC = 10
		}

		a := complexity.NewAnalyzer(complexity.WithMinComplexity(minC))

		rr, err := analyzers.Run(ws, a, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		var items []ComplexityResultItem

		results, ok := rr.Result.([]*complexity.Result)
		if ok {
			slices.SortStableFunc(results, func(a, b *complexity.Result) int {
				return cmp.Compare(b.CyclomaticComplexity, a.CyclomaticComplexity)
			})

			items = make([]ComplexityResultItem, len(results))
			for i, r := range results {
				items[i] = ComplexityResultItem{
					Function:             r.Function,
					File:                 r.File,
					Line:                 r.Line,
					CyclomaticComplexity: r.CyclomaticComplexity,
					CognitiveComplexity:  r.CognitiveComplexity,
					LinesOfCode:          r.LinesOfCode,
					Parameters:           r.Parameters,
					MaxNestingDepth:      r.MaxNestingDepth,
					Level:                r.Level,
				}
			}
		}

		return textResult(map[string]any{
			"results":        items,
			"count":          len(items),
			"min_complexity": minC,
		}), nil, nil
	})
}
