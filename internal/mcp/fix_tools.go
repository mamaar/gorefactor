package mcp

import (
	"context"
	"fmt"
	"go/ast"
	"maps"
	"slices"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inline"
	"golang.org/x/tools/go/analysis/passes/modernize"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/fixes"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

// --- run_go_fix ---

type RunGoFixInput struct {
	Analyzers []string `json:"analyzers,omitempty" jsonschema:"analyzer names to run (default: modernize.Suite plus inline); name appendclipped, bloop, fmtappendf or slicesdelete here to run those; an unknown name errors with the valid names"`
	Package   string   `json:"package,omitempty" jsonschema:"specific package to fix"`
	DryRun    bool     `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

type (
	GoFixItem    = fixes.Item
	GoFixSkipped = fixes.Skipped
)

func registerFixTools(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "run_go_fix",
		Description: "Run go fix's modernizers in-process and apply their suggested fixes through the refactoring plan pipeline (dry_run gives diffs). " +
			"Runs every analyzer in golang.org/x/tools modernize.Suite (e.g. any, rangeint, minmax, slicescontains, mapsloop, forvar) plus `inline`, or the subset named in `analyzers`; appendclipped, bloop, fmtappendf and slicesdelete are left out of the default set and run only when named. " +
			"`inline` applies `//go:fix inline` directives on functions declared in the workspace, not ones from dependencies. buildtag and hostport are not covered. Every fix is type-checked before it is applied; one whose result would not type-check is listed under `skipped` with the error. " +
			"Generated files are skipped and listed under `skipped`, as are fixes that overlap an earlier fix; run again to pick those up. Packages, and test files, with type errors are not analyzed and are listed under `skipped_packages`. " +
			"Unexported functions with the directive that no longer have a caller are listed under `orphaned_helpers` after an apply; safe_delete removes them. " +
			"Fixes such as errorsastype write `if x, ok := ...; ok`, which the ifinit linter flags: run fix_if_init_assignments after this tool, not before.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in RunGoFixInput) (*mcpsdk.CallToolResult, any, error) {
		selected, err := selectModernizers(in.Analyzers)
		if err != nil {
			return errResult(err), nil, nil
		}

		sel, changes, err := collectFixes(state, selected, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		if len(changes) == 0 {
			return textResult(map[string]any{
				"files_modified":   []string{},
				"changes_count":    0,
				"fixed":            []GoFixItem{},
				"skipped":          sel.Skipped,
				"skipped_packages": sel.SkippedPackages,
				"message":          "No modernizer fixes found",
			}), nil, nil
		}

		plan := analyzers.ChangesToPlan(changes)

		result, err := executePlan(state, plan, "Apply go fix modernizers", in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		out := map[string]any{
			"files_modified":   result.ModifiedFiles,
			"changes_count":    result.ChangeCount,
			"fixed":            sel.Items(),
			"skipped":          sel.Skipped,
			"skipped_packages": sel.SkippedPackages,
		}

		if !in.DryRun && removesCalls(sel) {
			orphans, err := orphanedHelpers(state, in.Package)
			if err != nil {
				return errResult(fmt.Errorf("the fixes were applied, but looking for orphaned helpers failed: %w", err)), nil, nil
			}

			out["orphaned_helpers"] = orphans
		}

		return textResult(withDryRun(out, result)), nil, nil
	})
}

// orphanedHelpers returns the unused functions with a //go:fix inline
// directive, which inlining their last call leaves behind.
func orphanedHelpers(state *MCPServer, pkgFilter string) ([]UnusedSymbolItem, error) {
	state.RLock()
	defer state.RUnlock()

	report, err := findUnused(state, UnusedInput{Package: pkgFilter})
	if err != nil {
		return nil, err
	}

	ws, err := state.GetWorkspace()
	if err != nil {
		return nil, err
	}

	var orphans []refactor.UnusedFinding

	for _, f := range report.Unused {
		file, _, err := ws.FindFile(f.Symbol.File)
		if err == nil && hasInlineDirective(file.AST, f.Symbol.Name) {
			orphans = append(orphans, f)
		}
	}

	return unusedItems(orphans), nil
}

// hasInlineDirective reports whether file declares the function name with a
// //go:fix inline directive.
func hasInlineDirective(file *ast.File, name string) bool {
	return slices.ContainsFunc(file.Decls, func(d ast.Decl) bool {
		fn, ok := d.(*ast.FuncDecl)

		return ok && fn.Recv == nil && fn.Name.Name == name && fn.Doc != nil &&
			slices.ContainsFunc(fn.Doc.List, func(c *ast.Comment) bool { return c.Text == "//go:fix inline" })
	})
}

// collectFixes runs the selected analyzers and picks their fixes, holding the
// state's read lock only while it reads the workspace.
func collectFixes(state *MCPServer, selected []*analysis.Analyzer, pkgFilter string) (*fixes.Selection, []types.Change, error) {
	state.RLock()
	defer state.RUnlock()

	ws, err := state.GetWorkspace()
	if err != nil {
		return nil, nil, err
	}

	// Type-checking is lazy and the modernizers need TypesInfo.
	state.GetEngine().EnsureTypeCheckedPackage(ws, pkgFilter)

	sel := fixes.New(ws)

	var runs []analyzerDiagnostics

	var all []analysis.Diagnostic

	for _, a := range selected {
		// The modernizers leave what C declares alone, so cgo packages are fixed too.
		rr, err := analyzers.Run(ws, a, pkgFilter, analyzers.WithCgoPackages())
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", a.Name, err)
		}

		runs = append(runs, analyzerDiagnostics{a.Name, rr.Diagnostics})
		all = append(all, rr.Diagnostics...)
		sel.SkippedPackages = mergeSorted(sel.SkippedPackages, rr.Skipped)
	}

	// Widen before selection so overlaps are judged on the edits that will apply.
	fixes.WidenDeletions(ws, all)

	for _, run := range runs {
		sel.Add(run.analyzer, run.diags)
	}

	return sel, sel.Verified(state.GetEngine().Importer(ws)), nil
}

type analyzerDiagnostics struct {
	analyzer string
	diags    []analysis.Diagnostic
}

func mergeSorted(a, b []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(slices.Concat(a, b))))
}

// defaultAnalyzers is every analyzer a run covers when none is named.
func defaultAnalyzers() []*analysis.Analyzer {
	return append(slices.Clone(modernize.Suite), inline.Analyzer)
}

// namedOnlyAnalyzers are the modernizers x/tools leaves out of Suite as unsafe;
// they run only when named.
var namedOnlyAnalyzers = []*analysis.Analyzer{
	modernize.AppendClippedAnalyzer,
	modernize.BLoopAnalyzer,
	modernize.FmtAppendfAnalyzer,
	modernize.SlicesDeleteAnalyzer,
}

// selectModernizers resolves names against the default and named-only analyzers; no names means the default set.
func selectModernizers(names []string) ([]*analysis.Analyzer, error) {
	if len(names) == 0 {
		return defaultAnalyzers(), nil
	}

	return analyzersNamed(names, slices.Concat(defaultAnalyzers(), namedOnlyAnalyzers))
}

// analyzersNamed returns the analyzers of available that names lists, in name
// order. An unknown name is an error that gives the valid ones.
func analyzersNamed(names []string, available []*analysis.Analyzer) ([]*analysis.Analyzer, error) {
	byName := make(map[string]*analysis.Analyzer)
	for _, a := range available {
		byName[a.Name] = a
	}

	var selected []*analysis.Analyzer

	for _, name := range slices.Compact(slices.Sorted(slices.Values(names))) {
		a, ok := byName[name]
		if !ok {
			valid := slices.Sorted(maps.Keys(byName))
			return nil, fmt.Errorf("unknown analyzer %q; valid analyzers: %s", name, strings.Join(valid, ", "))
		}

		selected = append(selected, a)
	}

	return selected, nil
}

// generatedFilesIn returns the generated files of the package pkgFilter names,
// or of all packages, relative to the workspace root.
func generatedFilesIn(ws *types.Workspace, pkgFilter string) []string {
	files := []string{}

	for path, pkg := range ws.Packages {
		if pkgFilter != "" && path != types.ResolvePackagePath(ws, pkgFilter) {
			continue
		}

		for _, group := range []map[string]*types.File{pkg.Files, pkg.TestFiles} {
			for _, f := range group {
				if f.Generated {
					files = append(files, relativeTo(ws.RootPath, f.Path))
				}
			}
		}
	}

	slices.Sort(files)

	return files
}

// removesCalls reports whether a selected fix puts something else in place of a
// call to a helper, which may have been its last.
func removesCalls(s *fixes.Selection) bool {
	return slices.ContainsFunc(s.Picks, func(p fixes.Pick) bool {
		return p.Item.Analyzer == inline.Analyzer.Name || p.Item.Analyzer == modernize.NewExprAnalyzer.Name
	})
}
