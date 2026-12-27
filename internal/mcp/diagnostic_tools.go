package mcp

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/module"
	"github.com/mamaar/gorefactor/pkg/navigation"
	"github.com/mamaar/gorefactor/pkg/types"
)

// --- diagnostics ---

type DiagnosticsInput struct {
	Package string `json:"package,omitempty" jsonschema:"package to report on (default: all)"`
}

type DiagnosticFinding struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	Severity string `json:"severity"`
	Source   string `json:"source"`
	Message  string `json:"message"`
}

var severityNames = map[navigation.Severity]string{
	navigation.SeverityError:   "error",
	navigation.SeverityWarning: "warning",
	navigation.SeverityHint:    "hint",
}

func registerDiagnosticTools(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "diagnostics",
		Description: "List what is wrong in the workspace or one `package`, by file and line: compiler errors under every build configuration, and under the default one the findings of the go vet passes (warning) and of gorefactor's analyzers (hint), as the language server shows them. " +
			"A package with syntax errors gets those only, and what imports it nothing. unusedexport, unusedparam, singleimpliface and singleuserfunc are left out while anything does not compile. Modules nested below the root are not reported on: load one to check it. " +
			"Passes that need facts about dependencies are left out: inline, lostcancel, nilness, printf, unusedwrite, newexpr. `//nolint` is honoured. An analyzer that fails is listed in failures, beside the findings of the rest.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DiagnosticsInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		found, failures, err := diagnostics(ctx, state, ws, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		out := map[string]any{"diagnostics": found, "total_count": len(found)}
		if len(failures) > 0 {
			out["failures"] = failures
		}

		return textResult(out), nil, nil
	})
}

// diagnostics returns the diagnostics of the package pkg names, or of all, in
// file order, and the analyzers that failed.
func diagnostics(ctx context.Context, state *MCPServer, ws *types.Workspace, pkg string) ([]DiagnosticFinding, []string, error) {
	dirs := slices.DeleteFunc(state.set.Sources().Dirs(), func(dir string) bool { return !navigation.InModule(ws.RootPath, dir) })

	if pkg != "" {
		dir := types.ResolvePackagePath(ws, pkg)
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(ws.RootPath, dir) // one that only other configurations build
		}

		if !slices.Contains(dirs, dir) {
			return nil, nil, fmt.Errorf("package %q is not in the workspace", pkg)
		}

		dirs = []string{dir}
	}

	found := []DiagnosticFinding{}
	seen := make(map[DiagnosticFinding]bool)
	add := func(list []navigation.Diagnostic) {
		for _, d := range list {
			content := contentOf(state.set.Sources(), d.Path)
			before := content[:min(d.Offset, len(content))]
			line, column := bytes.Count(before, []byte{'\n'})+1, len(before)-bytes.LastIndexByte(before, '\n')
			f := DiagnosticFinding{d.Path, line, column, severityNames[d.Severity], d.Source, d.Message}

			if !seen[f] {
				seen[f] = true
				found = append(found, f)
			}
		}
	}

	compiles := true

	_, _, err := state.GetEngine().EachView(func(v *analysis.View) ([]string, error) {
		err := v.Parser.EnsureAllTypeCheckedContext(ctx, v.Workspace)
		if err != nil {
			return nil, err
		}

		for _, dir := range dirs {
			errs, err := navigation.CompileErrors(ctx, v, dir)
			if err != nil {
				return nil, err
			}

			compiles = compiles && len(errs) == 0

			add(errs)
		}

		return nil, nil
	})
	if err != nil {
		return nil, nil, err
	}

	list := navigation.PackageAnalyzers
	// Uses in code that does not compile go unseen.
	if compiles {
		list = slices.Concat(list, navigation.ModuleAnalyzers)
	}

	// The module answers each question once, and the runs share what they can.
	opts := []analyzers.Option{analyzers.WithModule(module.Of(state.GetEngine())), analyzers.WithShared(analyzers.NewShared())}

	var failures []string

	for _, dir := range dirs {
		findings, err := navigation.Findings(ctx, state.set.Primary(), dir, list, opts...)
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}

		if err != nil {
			failures = append(failures, err.Error())
		}

		add(findings)
	}

	slices.SortStableFunc(found, func(a, b DiagnosticFinding) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
	})

	return found, failures, nil
}

// contentOf returns the text of the file at path as analyzed, or nil. Passes
// may report on files that are no Go sources.
func contentOf(tree *analysis.SourceTree, path string) []byte {
	f := tree.File(path)
	if f != nil {
		return f.Content
	}

	content, _ := os.ReadFile(path)

	return content
}
