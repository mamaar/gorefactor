package mcp

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/module"
	"github.com/mamaar/gorefactor/pkg/analyzers/paramcount"
	"github.com/mamaar/gorefactor/pkg/analyzers/resultcount"
	"github.com/mamaar/gorefactor/pkg/analyzers/suite"
	"github.com/mamaar/gorefactor/pkg/types"
)

// --- lint ---

type LintInput struct {
	Analyzers  []string `json:"analyzers,omitempty" jsonschema:"analyzer names to run (default: all); an unknown name errors with the valid names"`
	Package    string   `json:"package,omitempty" jsonschema:"specific package to lint"`
	MaxParams  int      `json:"max_params,omitempty" jsonschema:"parameters a function may have before paramcount reports it (default 5)"`
	MaxResults int      `json:"max_results,omitempty" jsonschema:"results a function may have before resultcount reports it (default 3)"`
}

type LintFinding struct {
	Analyzer string `json:"analyzer"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	Message  string `json:"message"`
}

func registerLintTools(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "lint",
		Description: "Run gorefactor's analyzers, the go vet passes and the other linters gorefactor-lint bundles, or the subset named in `analyzers`, and list the findings by file and line with a count per analyzer. " +
			"Reports the findings of the gorefactor-lint command, but leaves out the analyzers that need facts about dependencies: inline, lostcancel, nilness, printf, unusedwrite, newexpr, SA1019 and nolintlint. Naming one of these is an error; run gorefactor-lint for them. cgocall finds nothing here either. In packages that import \"C\" only gorefactor's own analyzers, wsl_v5 and the passes that run despite type errors report; such a package is listed in skipped_packages. An analyzer that fails on a package is listed in failures, beside the findings of the rest. A `//nolint` or `//nolint:<analyzer>` comment suppresses findings as in golangci-lint: on its own line, or in the whole declaration or statement below it; the detect_* and fix_* tools honour it too. Generated files are left out and counted in generated_files_skipped. On a large workspace narrow it with `package` or `analyzers`; the detect_* tools give more detail per finding and take options. " +
			"unusedexport, unusedparam, singleimpliface and singleuserfunc judge by the whole workspace under every build configuration, also with `package`; uses outside the workspace are not seen. A message that ends in a tool name and a JSON object is the call that fixes the finding.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in LintInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		state.GetEngine().EnsureTypeCheckedPackage(ws, in.Package)

		findings, skipped, failures, err := lint(ws, module.Of(state.GetEngine()), in)
		if err != nil {
			return errResult(err), nil, nil
		}

		counts := make(map[string]int)
		for _, f := range findings {
			counts[f.Analyzer]++
		}

		out := map[string]any{
			"findings":    findings,
			"total_count": len(findings),
			"counts":      counts,
		}

		generated := len(generatedFilesIn(ws, in.Package))
		if generated > 0 {
			out["generated_files_skipped"] = generated
		}

		if len(skipped) > 0 {
			out["skipped_packages"] = skipped
		}

		if len(failures) > 0 {
			out["failures"] = failures
		}

		return textResult(out), nil, nil
	})
}

// lint runs the analyzers in.Analyzers names, or all of them.
func lint(ws *types.Workspace, m *module.Module, in LintInput) ([]LintFinding, []string, []string, error) {
	selected := suite.WithoutFacts

	if len(in.Analyzers) > 0 {
		var err error

		selected, err = analyzersNamed(in.Analyzers, suite.WithoutFacts)
		if err != nil {
			return nil, nil, nil, err
		}
	}

	selected = slices.Clone(selected)
	for i, a := range selected {
		switch {
		case a == paramcount.Analyzer && in.MaxParams > 0:
			selected[i] = paramcount.NewAnalyzer(in.MaxParams)
		case a == resultcount.Analyzer && in.MaxResults > 0:
			selected[i] = resultcount.NewAnalyzer(in.MaxResults)
		}
	}

	return runLint(ws, m, selected, in.Package)
}

// runLint returns the findings in file order, the packages left unanalyzed and
// the analyzers that failed, whose other findings are among the rest.
func runLint(ws *types.Workspace, m *module.Module, selected []*analysis.Analyzer, pkg string) ([]LintFinding, []string, []string, error) {
	findings := []LintFinding{}

	var skipped, failures []string

	shared := analyzers.NewShared()

	for _, a := range selected {
		rr, err := analyzers.Run(ws, a, pkg, analyzers.WithModule(m), analyzers.WithShared(shared))
		if rr == nil {
			return nil, nil, nil, fmt.Errorf("%s: %w", a.Name, err)
		}

		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", a.Name, err))
		}

		skipped = mergeSorted(skipped, rr.Skipped)

		for _, d := range rr.Diagnostics {
			pos := ws.FileSet.Position(d.Pos)
			findings = append(findings, LintFinding{a.Name, pos.Filename, pos.Line, pos.Column, d.Message})
		}
	}

	slices.SortFunc(findings, func(a, b LintFinding) int {
		return cmp.Or(
			cmp.Compare(a.File, b.File),
			cmp.Compare(a.Line, b.Line),
			cmp.Compare(a.Column, b.Column),
			cmp.Compare(a.Analyzer, b.Analyzer),
			cmp.Compare(a.Message, b.Message),
		)
	})

	return findings, skipped, failures, nil
}
