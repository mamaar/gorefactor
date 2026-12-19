package mcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

// --- move_by_dependencies ---

type MoveByDependenciesInput struct {
	MoveSharedTo string   `json:"move_shared_to,omitempty" jsonschema:"target directory for shared symbols (e.g. pkg/)"`
	KeepInternal []string `json:"keep_internal,omitempty" jsonschema:"packages that should stay internal"`
	AnalyzeOnly  bool     `json:"analyze_only,omitempty" jsonschema:"if true, only analyze and suggest moves without applying"`
	DryRun       bool     `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

// --- organize_by_layers ---

type OrganizeByLayersInput struct {
	DomainLayer         string `json:"domain_layer,omitempty" jsonschema:"directory for domain layer (e.g. modules/)"`
	InfrastructureLayer string `json:"infrastructure_layer,omitempty" jsonschema:"directory for infrastructure layer (e.g. pkg/)"`
	ApplicationLayer    string `json:"application_layer,omitempty" jsonschema:"directory for application layer (e.g. internal/)"`
	ReorderImports      bool   `json:"reorder_imports,omitempty" jsonschema:"whether to reorder imports according to layers"`
	DryRun              bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

func registerDependencyTools(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "move_by_dependencies",
		Description: "Analyze the dependency graph and move symbols to reduce coupling. Shared symbols are moved to a common package. Candidates are identified in the default build configuration; each move is checked under every configuration and skipped, with the reason in skipped_sites, if it would break one. Every candidate whose move is acceptable on its own is moved in the same call, planned as one combined move; a candidate that is refused, or that uses another symbol moved in the same call from a different package, stays and is listed in skipped_sites.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in MoveByDependenciesInput) (*mcpsdk.CallToolResult, any, error) {
		unlock := state.readLock()
		defer unlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		plan, err := state.GetEngine().MoveByDependencies(ws, types.MoveByDependenciesRequest{
			Workspace:    ws.RootPath,
			MoveSharedTo: in.MoveSharedTo,
			KeepInternal: in.KeepInternal,
			AnalyzeOnly:  in.AnalyzeOnly,
		})
		if err != nil {
			return errResult(err), nil, nil
		}

		if in.AnalyzeOnly {
			return textResult(map[string]any{
				"description":    "dependency analysis",
				"affected_files": plan.AffectedFiles,
				"change_count":   len(plan.Changes),
				"impact":         plan.Impact,
			}), nil, nil
		}

		unlock()

		result, err := executePlan(state, plan, "move by dependencies", in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "organize_by_layers",
		Description: "Organize packages according to an architectural layer structure (domain, infrastructure, application).",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in OrganizeByLayersInput) (*mcpsdk.CallToolResult, any, error) {
		unlock := state.readLock()
		defer unlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		plan, err := state.GetEngine().OrganizeByLayers(ws, types.OrganizeByLayersRequest{
			Workspace:           ws.RootPath,
			DomainLayer:         in.DomainLayer,
			InfrastructureLayer: in.InfrastructureLayer,
			ApplicationLayer:    in.ApplicationLayer,
			ReorderImports:      in.ReorderImports,
		})
		if err != nil {
			return errResult(err), nil, nil
		}

		unlock()

		result, err := executePlan(state, plan, "organize by layers", in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "detect_cycles",
		Description: "Report production import cycles and import cycles through in-package test files, as import paths. Cycles are found under each build configuration separately and merged. Each entry has packages, one closed path per group of mutually importing packages, so a package in the group may not appear in it, and configs, the configurations it occurs in, omitted when it occurs in all. build_configs lists the configurations when there is more than one. Read-only.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in struct{}) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		report, err := state.GetEngine().DetectCycles()
		if err != nil {
			return errResult(err), nil, nil
		}

		out := map[string]any{
			"cycles_found": len(report.Cycles),
			"cycles":       report.Cycles,
			"test_cycles":  report.TestCycles,
		}
		if len(report.Configs) > 1 {
			out["build_configs"] = report.Configs
		}

		return textResult(out), nil, nil
	})
}

type DependencyUsageInput struct {
	MaxReferences  *int `json:"max_references,omitempty" jsonschema:"keep only the modules referenced at most this many times; 0 lists the direct requirements the code never references"`
	MultipleMajors bool `json:"multiple_majors,omitempty" jsonschema:"keep only the modules listed at another major version too, to find majors to consolidate"`
}

type DependencySymbolItem struct {
	Symbol         string `json:"symbol"`
	References     int    `json:"references"`
	TestReferences int    `json:"test_references"`
}

type DependencyPackageItem struct {
	Package        string                 `json:"package"`
	References     int                    `json:"references"`
	TestReferences int                    `json:"test_references"`
	Symbols        []DependencySymbolItem `json:"symbols"`
}

type DependencyModuleItem struct {
	Module         string                  `json:"module"`
	Version        string                  `json:"version"`
	Indirect       bool                    `json:"indirect,omitempty"`
	References     int                     `json:"references"`
	TestReferences int                     `json:"test_references"`
	Files          int                     `json:"files"`
	Packages       []DependencyPackageItem `json:"packages"`
	OtherMajors    []string                `json:"other_majors,omitempty"`
}

type ExtractionCandidatesInput struct {
	Package         string `json:"package" jsonschema:"the package to split: a path, directory or import path"`
	MaxDependencies *int   `json:"max_dependencies,omitempty" jsonschema:"keep only the candidates that drag along at most this many declarations; 0 keeps those depending on nothing in the package"`
	Limit           int    `json:"limit,omitempty" jsonschema:"candidates to return, from the top of the sorted list (default 50)"`
}

// defaultCandidates keeps the answer for a package with hundreds of
// declarations readable.
const defaultCandidates = 50

type ExtractionCandidateItem struct {
	Symbols     []string `json:"symbols"`
	DependsOn   []string `json:"depends_on"`
	Tier        int      `json:"tier"`
	Lines       int      `json:"lines"`
	UsedBy      int      `json:"used_by"`
	NeedsExport []string `json:"needs_export"`
	File        string   `json:"file"`
	Line        int      `json:"line"`
	Configs     []string `json:"configs,omitempty"`
	Blockers    []string `json:"blockers"`
}

type AnalyzeDependenciesInput struct {
	DetectBackwards bool   `json:"detect_backwards,omitempty" jsonschema:"detect backwards dependencies"`
	SuggestMoves    bool   `json:"suggest_moves,omitempty" jsonschema:"suggest symbol moves to improve structure"`
	Format          string `json:"format,omitempty" jsonschema:"mermaid to return the package graph as a Mermaid flowchart instead of JSON"`
}

func registerDependencyUsage(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "dependency_usage",
		Description: "Count how often the code references each module in go.mod, to find dependencies with few call sites that are candidates to inline or drop. Lists every module the code references, plus every direct requirement with 0 references when unused; indirect requirements appear only when referenced. Each module reports references, test_references (the part from _test.go files), files (distinct files referencing it) and packages, each with its symbols (Name, Type.Method or Type.Field; a field of an unnamed struct is its bare name), sorted by references ascending then name. " +
			"A reference is any use of an identifier declared in the module: a call, type, constant, field or method. The package qualifier in pkg.Name is not counted separately, so dep.Foo() is one reference. Test files are included. References are merged across build configurations, so a file several configurations check counts once. A package belongs to the longest required module path that is a path prefix of it; the standard library and workspace packages are not listed. " +
			"max_references keeps only the modules at or below that count. other_majors names the other listed modules with the same path apart from the major version suffix (/v2, gopkg.in/x.v2), computed before max_references applies; multiple_majors keeps only modules that have one, to find majors to consolidate. Files no configuration type-checks are listed in uncovered_files, and non-test files with a type error in type_error_files: references in them may be missing. Only the workspace root go.mod is read, and it is an error when there is none. Packages of the workspace's own module are never listed even when go.mod requires them. Counts only, no positions.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DependencyUsageInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		if in.MaxReferences != nil && *in.MaxReferences < 0 {
			return errResult(fmt.Errorf("max_references must not be negative, got %d", *in.MaxReferences)), nil, nil
		}

		report, err := state.GetEngine().DependencyUsageAcrossConfigs(refactor.DependencyUsageRequest{MaxReferences: in.MaxReferences, MultipleMajors: in.MultipleMajors})
		if err != nil {
			return errResult(err), nil, nil
		}

		items := make([]DependencyModuleItem, len(report.Modules))
		for i, m := range report.Modules {
			pkgs := make([]DependencyPackageItem, len(m.Packages))
			for j, p := range m.Packages {
				syms := make([]DependencySymbolItem, len(p.Symbols))
				for k, sym := range p.Symbols {
					syms[k] = DependencySymbolItem(sym)
				}

				pkgs[j] = DependencyPackageItem{Package: p.Package, References: p.References, TestReferences: p.TestReferences, Symbols: syms}
			}

			items[i] = DependencyModuleItem{
				Module: m.Module, Version: m.Version, Indirect: m.Indirect,
				References: m.References, TestReferences: m.TestReferences, Files: m.Files, Packages: pkgs, OtherMajors: m.OtherMajors,
			}
		}

		out := map[string]any{
			"dependencies": items,
			"total_count":  len(items),
		}
		addDetectHeader(out, ws, report.DetectHeader)

		return textResult(out), nil, nil
	})
}

func registerExtractionCandidates(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "extraction_candidates",
		Description: "List the top-level declarations of one package as candidates to move out of it, each with the in-package declarations it depends on, to split a package that has grown too large without creating an import cycle back to it. symbols is what to pass to move_symbol in one call; depends_on is symbols without the candidate's own names, and tier is its length: 0 depends on nothing in the package. Candidates are sorted by tier ascending, then unblocked before blocked, then lines descending, so the largest free-standing pieces that can move come first. " +
			"A type is one candidate with all its methods, including those declared on an alias of it (a method is never a candidate or a symbol), and the names of one declaration (var a, b = f()) or of a const group whose specs depend on each other (iota, implicit repetition), which move_symbol moves as one, are one. init, main of package main and blank names are not listed. Dependencies are the references between the package's declarations in non-test files, followed transitively; a cycle makes each member list the others. Test declarations are not candidates and add no dependencies. " +
			"lines sums the declarations of the whole set, methods included. used_by counts the units that stay in the package and reference the set (a type with its methods is one), each of which will import the new package. needs_export lists the unexported members of the set (Type.method for a method) that code staying in the package references, tests included: they must be exported when moved. blockers lists, in move_symbol's wording, what would make it refuse to move symbols as one call: a method of a type in the set declared in a _test.go file, an unexported struct field used by code that stays (once per field, at its first use), a type and an interface with an unexported method split by the move, a declaration in a generated file, and a declaration or reference that exists only outside the default build configuration. It is a cheap check, not a dry run: a candidate with no blockers can still be refused, and the set is the one each configuration sees alone. Blocked candidates sort after unblocked ones of the same tier. " +
			"Dependencies are the union over build configurations, so a reference under one configuration counts; configs names the configurations declaring a candidate, omitted when all do. max_dependencies keeps only candidates with tier at or below it. A large package yields hundreds: candidates holds the first `limit` of the sorted list and total_count counts them all. Files no configuration type-checks are listed in uncovered_files, and non-test files with a type error in type_error_files: dependencies in them may be missing. Read-only.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in ExtractionCandidatesInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		if in.MaxDependencies != nil && *in.MaxDependencies < 0 {
			return errResult(fmt.Errorf("max_dependencies must not be negative, got %d", *in.MaxDependencies)), nil, nil
		}

		if in.Limit < 0 {
			return errResult(fmt.Errorf("limit must not be negative, got %d", in.Limit)), nil, nil
		}

		_, found := ws.Packages[types.ResolvePackagePath(ws, in.Package)]
		if in.Package == "" || !found {
			return errResult(fmt.Errorf("package %q not found in the workspace", in.Package)), nil, nil
		}

		request := refactor.ExtractionCandidatesRequest{Packages: packageFilter(ws, in.Package), MaxDependencies: in.MaxDependencies}

		report, err := state.GetEngine().ExtractionCandidatesAcrossConfigs(request)
		if err != nil {
			return errResult(err), nil, nil
		}

		listed := report.Candidates[:min(cmp.Or(in.Limit, defaultCandidates), len(report.Candidates))]

		items := make([]ExtractionCandidateItem, len(listed))
		for i, c := range listed {
			items[i] = ExtractionCandidateItem{
				Symbols:     c.Symbols,
				DependsOn:   c.DependsOn,
				Tier:        c.Tier,
				Lines:       c.Lines,
				UsedBy:      c.UsedBy,
				NeedsExport: c.NeedsExport,
				File:        relativeTo(ws.RootPath, c.File),
				Line:        c.Line,
				Configs:     c.Configs,
				Blockers:    rootRelativeAll(ws.RootPath, c.Blockers),
			}
		}

		out := map[string]any{
			"candidates":  items,
			"total_count": len(report.Candidates),
		}
		addDetectHeader(out, ws, report.DetectHeader)

		return textResult(out), nil, nil
	})
}

func registerAnalyzeDependencies(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "analyze_dependencies",
		Description: "Analyze the dependency graph of the workspace without changing it. Covers every build configuration: imports, dependencies and symbol counts are those of all files, and build_configs lists the configurations when there is more than one. Returns package_coupling (import and symbol counts per package) and dependency_graph: PackageImports (package directory to the import paths of its non-test files), PackageDeps (package directory to the directories of the workspace packages it depends on, transitively, through non-test files), and ImportCycles and TestImportCycles (each {packages: closed path of package directories, one per group of mutually importing packages, so a package in the group may not appear in it; configs: the configurations where the group is cyclic, omitted when all}; cycles are found under each configuration separately, so edges from different configurations never combine). detect_backwards adds backwards_dependencies, imports from an inner layer (domain, core, model) to an outer one (handler, infra, repository), classified by the names in a package's directory below the workspace root, or in the import path of a package outside it. suggest_moves adds suggested_moves, exported symbols referenced from two or more other packages, with the referencing packages, computed in the default build configuration only (as move_by_dependencies picks its candidates). " +
			"format \"mermaid\" returns instead a Mermaid flowchart as plain text: a node per workspace package, labelled by its directory relative to the workspace root, and an edge per direct import of a workspace package from non-test files under any configuration; it cannot be combined with detect_backwards or suggest_moves.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in AnalyzeDependenciesInput) (*mcpsdk.CallToolResult, any, error) {
		switch {
		case in.Format != "" && in.Format != "mermaid":
			return errResult(fmt.Errorf("unknown format %q: want mermaid, or none for JSON", in.Format)), nil, nil
		case in.Format == "mermaid" && (in.DetectBackwards || in.SuggestMoves):
			return errResult(errors.New("format mermaid draws only the package graph: leave out detect_backwards and suggest_moves")), nil, nil
		}

		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		report, err := state.GetEngine().AnalyzeDependenciesAcrossConfigs(types.AnalyzeDependenciesRequest{
			Workspace:           ws.RootPath,
			DetectBackwardsDeps: in.DetectBackwards,
			SuggestMoves:        in.SuggestMoves,
		})
		if err != nil {
			return errResult(err), nil, nil
		}

		if in.Format == "mermaid" {
			return &mcpsdk.CallToolResult{
				Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: mermaidGraph(ws.RootPath, report.Graph.LocalImports)}},
			}, nil, nil
		}

		plan := report.Plan
		impact := *plan.Impact

		result := map[string]any{
			"affected_files":   plan.AffectedFiles,
			"change_count":     len(plan.Changes),
			"package_coupling": impact.PackageCoupling,
			"dependency_graph": report.Graph,
		}
		if len(report.Configs) > 1 {
			result["build_configs"] = report.Configs
		}

		if in.SuggestMoves {
			result["suggested_moves"] = impact.SuggestedMoves
		}

		if in.DetectBackwards {
			result["backwards_dependencies"] = impact.BackwardsDependencies
		}

		impact.PackageCoupling, impact.SuggestedMoves, impact.BackwardsDependencies = nil, nil, nil
		result["impact"] = impact

		return textResult(result), nil, nil
	})
}

// mermaidGraph draws edges, keyed by package directory, as a Mermaid flowchart
// whose nodes are labelled by their directory relative to root.
func mermaidGraph(root string, edges map[string][]string) string {
	dirs := slices.Sorted(maps.Keys(edges))
	ids := make(map[string]string, len(dirs))

	var b strings.Builder
	b.WriteString("graph TD\n")

	for i, dir := range dirs {
		ids[dir] = "n" + strconv.Itoa(i)

		rel, _ := filepath.Rel(root, dir) // both absolute, so Rel cannot fail
		fmt.Fprintf(&b, "  %s[\"%s\"]\n", ids[dir], filepath.ToSlash(rel))
	}

	for _, dir := range dirs {
		for _, to := range edges[dir] {
			fmt.Fprintf(&b, "  %s --> %s\n", ids[dir], ids[to])
		}
	}

	return b.String()
}

// rootRelativeAll drops the workspace root from the paths inside messages.
func rootRelativeAll(root string, messages []string) []string {
	out := make([]string, len(messages))
	for i, m := range messages {
		out[i] = strings.ReplaceAll(m, root+string(filepath.Separator), "")
	}

	return out
}
