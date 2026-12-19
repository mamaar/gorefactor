package mcp

import (
	"context"
	"fmt"
	"go/ast"
	"slices"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/errorwrap"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

type DetectImproperErrorWrappingInput struct {
	Package       string `json:"package,omitempty" jsonschema:"specific package to analyze"`
	SeverityLevel string `json:"severity_level,omitempty" jsonschema:"filter by severity: critical, warning, or info (default critical)"`
}

type ErrorWrappingViolationItem struct {
	File              string `json:"file"`
	Line              int    `json:"line"`
	Column            int    `json:"column"`
	Function          string `json:"function_name"`
	ViolationType     string `json:"violation_type"`
	CurrentCode       string `json:"current_code"`
	ContextSuggestion string `json:"context_suggestion"`
	Severity          string `json:"severity"`
	SkipReason        string `json:"skip_reason,omitempty"`
}

type FixErrorWrappingInput struct {
	Package       string `json:"package,omitempty" jsonschema:"specific package to fix"`
	SeverityLevel string `json:"severity_level,omitempty" jsonschema:"fix violations at this severity or higher: critical, warning, or info (default critical)"`
	DryRun        bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`

	ExcludeFunctions []string `json:"exclude_functions,omitempty" jsonschema:"functions (Func or Type.Method) whose sites, func literals inside them included, are left untouched and listed as skipped"`
	ExcludeSites     []string `json:"exclude_sites,omitempty" jsonschema:"single violations to leave untouched and list as skipped, as file:line with the line detect_improper_error_wrapping reports; a site without a violation is an error"`
}

// ErrorWrappingSkippedItem describes a violation the fixer left unmodified.
type ErrorWrappingSkippedItem struct {
	File       string `json:"file"`
	Line       int    `json:"line"`
	Function   string `json:"function"`
	Snippet    string `json:"snippet"`
	SkipReason string `json:"skip_reason"`
}

func registerDetectImproperErrorWrapping(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "detect_improper_error_wrapping",
		Description: "Detect errors returned without wrapping context or using wrong format verb. Finds bare `return err`, `fmt.Errorf` with `%v` instead of `%w`, and error messages without descriptive context. skip_reason says why fix_error_wrapping would leave a violation alone.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DetectImproperErrorWrappingInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		sev := errorwrap.Severity(in.SeverityLevel)
		if sev == "" {
			sev = errorwrap.SeverityCritical
		}

		a := errorwrap.NewAnalyzer(errorwrap.WithSeverity(sev), contextFromCallers(state, ws))

		rr, err := analyzers.Run(ws, a, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		var items []ErrorWrappingViolationItem

		results, ok := rr.Result.([]*errorwrap.Result)
		if ok {
			items = make([]ErrorWrappingViolationItem, len(results))
			for i, v := range results {
				items[i] = ErrorWrappingViolationItem{
					File:              v.File,
					Line:              v.Line,
					Column:            v.Column,
					Function:          v.Function,
					ViolationType:     v.ViolationType,
					CurrentCode:       v.CurrentCode,
					ContextSuggestion: v.ContextSuggestion,
					Severity:          v.Severity,
					SkipReason:        v.SkipReason,
				}
			}
		}

		return textResult(map[string]any{
			"violations":  items,
			"total_count": len(items),
		}), nil, nil
	})
}

func registerFixErrorWrapping(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "fix_error_wrapping",
		Description: "Automatically fix improper error wrapping. Wraps a bare `return err` with `fmt.Errorf` only where err is provably non-nil (inside an `if err != nil` branch, not reassigned before the return; adding the fmt import when the file lacks it), replaces `%v` with `%w`, and replaces generic error messages with descriptive context derived from the function name, with the receiver type or package in front of a name of one word. An error from a recursive call, and one returned inside a func literal that is passed to a call, is not a violation: it gets the context where the function itself returns it. Context-adding sites in `exclude_functions` (not `%v`→`%w`, which keeps the message), sites in `exclude_sites`, functions whose context some caller in the workspace already adds, and sites in a file where another package is named fmt, are left unmodified and reported in `skipped`. To leave a site out for good, put `//nolint:errorwrap // reason` on its line or above the function. Generated files are left out and listed in `generated_files`. The plan is type-checked before it is applied: new type errors refuse the apply and appear as `blocking_issue` in a dry run.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in FixErrorWrappingInput) (*mcpsdk.CallToolResult, any, error) {
		unlock := state.readLock()
		defer unlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		sev := errorwrap.Severity(in.SeverityLevel)
		if sev == "" {
			sev = errorwrap.SeverityCritical
		}

		excludedSites := resolveSites(ws, in.ExcludeSites)
		a := errorwrap.NewAnalyzer(errorwrap.WithSeverity(sev), errorwrap.WithExcludedFunctions(in.ExcludeFunctions...),
			errorwrap.WithExcludedSites(excludedSites...), contextFromCallers(state, ws))

		rr, err := analyzers.Run(ws, a, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		generated := generatedFilesIn(ws, in.Package)

		results, _ := rr.Result.([]*errorwrap.Result)

		for i, site := range excludedSites {
			if !slices.ContainsFunc(results, func(r *errorwrap.Result) bool { return fmt.Sprintf("%s:%d", r.File, r.Line) == site }) {
				return errResult(fmt.Errorf("exclude_sites: no violation at %s", in.ExcludeSites[i])), nil, nil
			}
		}

		var skipped []ErrorWrappingSkippedItem
		var needFmt []string

		for _, r := range results {
			if r.Skipped {
				skipped = append(skipped, ErrorWrappingSkippedItem{
					File: r.File, Line: r.Line, Function: r.Function, Snippet: r.CurrentCode, SkipReason: r.SkipReason,
				})
			}

			if r.NeedsFmtImport && !slices.Contains(needFmt, r.File) {
				needFmt = append(needFmt, r.File)
			}
		}

		changes := analyzers.FillOldText(ws, analyzers.DiagnosticsToChanges(ws.FileSet, rr.Diagnostics))
		for _, file := range needFmt {
			c := refactor.GenerateAddImportChange(ws, file, "", "fmt")
			if c != nil {
				changes = append(changes, *c)
			}
		}

		if len(changes) == 0 {
			message := "No error wrapping violations found"
			if len(skipped) > 0 {
				message = "All error wrapping sites found were skipped; see skipped"
			}

			return textResult(map[string]any{
				"generated_files":    generated,
				"files_modified":     []string{},
				"changes_count":      0,
				"errors_wrapped":     0,
				"format_verbs_fixed": 0,
				"contexts_added":     0,
				"skipped":            skipped,
				"skipped_count":      len(skipped),
				"message":            message,
			}), nil, nil
		}

		// Count fix types from results.
		errorsWrapped := 0
		formatVerbsFixed := 0
		contextsAdded := 0

		for _, r := range results {
			if r.Skipped {
				continue
			}

			switch r.ViolationType {
			case errorwrap.BareReturn:
				errorsWrapped++
			case errorwrap.FormatVerbV:
				formatVerbsFixed++
			case errorwrap.NoContext:
				contextsAdded++
			}
		}

		result, err := executeVerified(state, ws, changes, "Fix error wrapping", in.DryRun, unlock)
		if err != nil {
			return errResult(err), nil, nil
		}

		out := map[string]any{
			"generated_files":    generated,
			"files_modified":     result.ModifiedFiles,
			"changes_count":      result.ChangeCount,
			"errors_wrapped":     errorsWrapped,
			"format_verbs_fixed": formatVerbsFixed,
			"contexts_added":     contextsAdded,
			"skipped":            skipped,
			"skipped_count":      len(skipped),
		}

		return textResult(withDryRun(out, result)), nil, nil
	})
}

// resolveSites makes the file of each file:line absolute.
func resolveSites(ws *types.Workspace, sites []string) []string {
	resolved := make([]string, len(sites))
	for i, site := range sites {
		resolved[i] = resolveFile(ws, site)
	}

	return resolved
}

// contextFromCallers tells errorwrap which functions any caller in the
// workspace wraps already. It type-checks every package.
func contextFromCallers(state *MCPServer, ws *types.Workspace) errorwrap.Option {
	state.GetEngine().EnsureTypeCheckedPackage(ws, "")

	var names []string

	for _, pkg := range ws.Packages {
		if pkg.TypesInfo == nil {
			continue
		}

		files := make([]*ast.File, 0, len(pkg.Files))
		for _, f := range pkg.Files {
			files = append(files, f.AST)
		}

		names = append(names, errorwrap.ContextFromCallers(pkg.TypesInfo, files)...)
	}

	return errorwrap.WithContextFromCallers(names...)
}
