package mcp

import (
	"cmp"
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

type UnusedInput struct {
	IncludeExported bool     `json:"include_exported,omitempty" jsonschema:"include exported (public) symbols, judged by use within the workspace only"`
	Package         string   `json:"package,omitempty" jsonschema:"restrict the report to one package, given as import path, directory or workspace-relative path"`
	RootMarkers     []string `json:"root_markers,omitempty" jsonschema:"functions given as importpath.Func; a test function that calls one is live, and so is everything it reaches"`
	RootPackages    []string `json:"root_packages,omitempty" jsonschema:"packages, as import path, directory or workspace-relative path, whose exported API is an entry point (bound to another language, e.g. by gomobile)"`
}

type UnusedSymbolItem struct {
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Package      string `json:"package"`
	File         string `json:"file"`
	Line         int    `json:"line"`
	Exported     bool   `json:"exported"`
	SafeToDelete bool   `json:"safe_to_delete"`
	Reason       string `json:"reason"`
	// Configs names the build configurations that declare the symbol. Omitted
	// when every configuration does.
	Configs []string `json:"configs,omitempty"`
	// ReferencedFrom are up to five declarations, tests or unused code, that
	// refer to the symbol without keeping it alive.
	ReferencedFrom []ReferrerItem `json:"referenced_from,omitempty"`
	// PossibleUse is where a file no build configuration type-checks names
	// the symbol, or where a value equal to the constant may arrive at run time.
	PossibleUse *PossibleUseItem `json:"possible_use,omitempty"`
}

type ReferrerItem struct {
	Name string `json:"name"`
	File string `json:"file"`
	Line int    `json:"line"`
}

type PossibleUseItem struct {
	File    string   `json:"file"`
	Line    int      `json:"line"`
	Configs []string `json:"configs,omitempty"`
	Reason  string   `json:"reason"`
}

type ReachableReferencesInput struct {
	EntryPackage string   `json:"entry_package" jsonschema:"the package main to start from, as import path, directory or workspace-relative path"`
	Targets      []string `json:"targets" jsonschema:"functions or methods to find references to: pkg.Func, pkg.Type.Method, or a package path for all its exported funcs and methods"`
	IncludeTests bool     `json:"include_tests,omitempty" jsonschema:"also treat test functions of the examined packages as entry points"`
	Within       string   `json:"within_function,omitempty" jsonschema:"only report sites in code this function (pkg.Func or pkg.Type.Method) reaches; the live types still come from the whole entry_package program"`
}

type ReachableSiteItem struct {
	Package   string   `json:"package"`
	File      string   `json:"file"`
	Line      int      `json:"line"`
	Enclosing string   `json:"enclosing"`
	Target    string   `json:"target"`
	Kind      string   `json:"kind"`
	Configs   []string `json:"configs,omitempty"`
	Path      []string `json:"path"`
}

type BodilessPackageItem struct {
	Package string   `json:"package"`
	Reason  string   `json:"reason"`
	Configs []string `json:"configs,omitempty"`
}

func registerUnused(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "unused",
		Description: "Find unused symbols in the workspace. A symbol is reported when no build configuration (GOOS/GOARCH variants, custom build tags) covering the workspace uses it. " +
			"References from _test.go files do not count for symbols declared in non-test files, and neither do references from code that is itself unused. A function with a cgo //export directive is an entry point, and so are the exported declarations of a Go file that non-test code embeds with go:embed. " +
			"By default only unexported symbols are reported; include_exported adds exported ones, judged by use within the workspace only. " +
			"root_markers (importpath.Func, e.g. \"example.com/m/skip.ManualTool\") makes a test function that calls one of them an entry point: what it reaches, through test helpers and production code, is live (for manual tools gated by a skip helper). " +
			"root_packages makes the exported API of those packages an entry point, for packages another language calls (gomobile bind). " +
			"safe_to_delete is true only for an unexported symbol with no references outside its own declaration. When referenced_from is present, those tests or unused callers must go first and safe_delete refuses while they exist. Exported symbols are never marked safe, because use outside the workspace is not visible. " +
			"A symbol that a file no configuration type-checks mentions, or that is named unresolved in a file with a type error, is listed under possibly_used instead. " +
			"So is a constant of a defined type that live code may give an equal value at run time, by a non-constant conversion (Color(s)) or by decoding (a pointer holding the type passed as an empty interface, as to json.Unmarshal); possible_use is that site. " +
			"A symbol declared in a file with a generated-code header is listed under generated instead: change its generator to remove it. " +
			"A method declared in a named workspace interface is reported when no live non-test code needs it: it is judged by type-checking the workspace, tests included, without it (the check safe_delete makes). Errors in live non-test code mean it is used (a call, a conversion to an interface that declares it, a struct embedding the interface, a type argument, a comparison); errors only in tests give the cause only tests, only in unused code only unused code, and safe_to_delete is false then. It counts as exported when its name is and the interface, or an interface embedding it at any depth, is exported or is reachable from the type of an exported package-level declaration (a signature, an exported field or variable, an embedded field, an alias); root_packages follow the same rule. " +
			"It is also kept when the interface or one embedding it is the target of a type assertion or type switch case, and when it is a marker (no parameters, no results, empty bodies in every implementation, promoted ones included). safe_to_delete is true only when an unforced safe_delete would accept it. Its reason says that safe_delete removes it from the interface, and that propagate also removes the implementations nothing else uses; the implementations are judged as before. " +
			"Not seen: uses through reflection on composite types, templates loaded from files, and generics outside the workspace that assert to their type argument.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in UnusedInput) (*mcpsdk.CallToolResult, any, error) {
		// The read lock stays held until the report exists: a watcher batch
		// takes the write lock and may drop a view being analysed.
		unlock := state.readLock()
		defer unlock()

		report, err := findUnused(state, in)

		unlock()

		if err != nil {
			return errResult(err), nil, nil
		}

		out := map[string]any{
			"unused_symbols": unusedItems(report.Unused),
			"count":          len(report.Unused),
		}
		if len(report.PossiblyUsed) > 0 {
			out["possibly_used"] = unusedItems(report.PossiblyUsed)
		}

		if len(report.Generated) > 0 {
			out["generated"] = unusedItems(report.Generated)
		}

		if len(report.Configs) > 1 {
			out["build_configs"] = report.Configs
		}

		return textResult(out), nil, nil
	})
}

func registerReachableReferences(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "reachable_references",
		Description: "Find the call sites and references of target functions or methods that run when a program runs: those in code reachable from main of entry_package, across the workspace packages it imports. " +
			"Each site lists the declarations from a root (main, init, package-level var, or a method called by code outside the workspace) to the enclosing one in path, and kind is call or reference (a func value that is not called). " +
			"Reachability is rapid type analysis: a function is reachable if it is called, taken as a value, or dispatched through an interface that a live conversion of its type satisfies; a method named by an interface outside the workspace (String, ServeHTTP, ...) counts as called when its type is converted; exported funcs are not roots. A call to an interface method that may dispatch to a target method is not counted as a site of that target. Dynamic dispatch through reflection, go:linkname and assembly is not modelled. " +
			"Packages whose code cannot be analysed (cgo, unresolved identifiers, test packages that do not type-check) are listed in bodiless_packages: calls inside them are missing from sites. An entry_package of that kind is an error. " +
			"Sites are merged across build configurations; configs names those that reach a site, omitted when all do. Test code counts only with include_tests.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in ReachableReferencesInput) (*mcpsdk.CallToolResult, any, error) {
		unlock := state.readLock()
		defer unlock()

		ws, err := state.GetWorkspace()

		var report *refactor.ReachableReport
		if err == nil {
			report, err = state.GetEngine().ReachableAcrossConfigs(refactor.ReachableRequest{Entry: in.EntryPackage, Targets: in.Targets, IncludeTests: in.IncludeTests, Within: in.Within})
		}

		unlock()

		if err != nil {
			return errResult(err), nil, nil
		}

		items := make([]ReachableSiteItem, len(report.Sites))
		byPackage, byTarget := map[string]int{}, map[string]int{}

		for i, f := range report.Sites {
			items[i] = ReachableSiteItem{Package: f.Package, File: f.File, Line: f.Line, Enclosing: f.Enclosing, Target: f.Target, Kind: f.Kind, Configs: f.Configs, Path: f.Path}
			byPackage[f.Package]++
			byTarget[f.Target]++
		}

		out := map[string]any{
			"sites":   items,
			"count":   len(items),
			"summary": map[string]any{"by_package": byPackage, "by_target": byTarget},
		}
		if len(report.Configs) > 1 {
			out["build_configs"] = report.Configs
		}

		if len(report.Bodiless) > 0 {
			bodiless := make([]BodilessPackageItem, len(report.Bodiless))
			for i, b := range report.Bodiless {
				bodiless[i] = BodilessPackageItem{Package: b.Package, Reason: b.Reason, Configs: b.Configs}
			}

			out["bodiless_packages"] = bodiless
		}

		if len(report.Unchecked) > 0 {
			out["uncovered_files"] = uncheckedFileInfos(report.Unchecked, ws.RootPath)
		}

		return textResult(out), nil, nil
	})
}

// findUnused runs the unused analysis under every build configuration. The
// caller holds the read lock.
func findUnused(state *MCPServer, in UnusedInput) (*refactor.UnusedReport, error) {
	ws, err := state.GetWorkspace()
	if err != nil {
		return nil, fmt.Errorf("find unused: %w", err)
	}

	req := refactor.UnusedRequest{IncludeExported: in.IncludeExported, RootMarkers: in.RootMarkers}
	for _, p := range in.RootPackages {
		importPath, err := workspaceImportPath(ws, p)
		if err != nil {
			return nil, fmt.Errorf("find unused: root package: %w", err)
		}

		req.RootPackages = append(req.RootPackages, importPath)
	}

	if in.Package != "" {
		importPath, err := workspaceImportPath(ws, in.Package)
		if err != nil {
			return nil, fmt.Errorf("find unused: %w", err)
		}

		req.Packages = []string{importPath}
	}

	return state.GetEngine().UnusedAcrossConfigs(req)
}

func unusedItems(findings []refactor.UnusedFinding) []UnusedSymbolItem {
	items := make([]UnusedSymbolItem, len(findings))
	for i, f := range findings {
		items[i] = UnusedSymbolItem{
			Name:         f.Symbol.Name,
			Kind:         f.Symbol.Kind.String(),
			Package:      f.Symbol.Package,
			File:         f.Symbol.File,
			Line:         f.Symbol.Line,
			Exported:     f.Symbol.Exported,
			SafeToDelete: f.SafeToDelete,
			Reason:       f.Reason,
			Configs:      f.Configs,
		}
		for _, ref := range f.Referrers {
			items[i].ReferencedFrom = append(items[i].ReferencedFrom, ReferrerItem{Name: ref.Name, File: ref.File, Line: ref.Line})
		}

		use := f.PossibleUse
		if use != nil {
			items[i].PossibleUse = &PossibleUseItem{File: use.File, Line: use.Line, Configs: use.Configs, Reason: cmp.Or(use.Unverified, use.Implicit)}
		}
	}

	return items
}

// workspaceImportPath returns the import path of the workspace package p
// names as import path, directory or workspace-relative path.
func workspaceImportPath(ws *types.Workspace, p string) (string, error) {
	pkg := ws.Packages[types.ResolvePackagePath(ws, p)]
	if pkg == nil {
		return "", fmt.Errorf("package %q is not in the workspace", p)
	}

	return pkg.ImportPath, nil
}
