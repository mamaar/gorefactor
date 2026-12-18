package refactor

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// MoveByDependenciesOperation implements moving symbols based on dependency analysis
type MoveByDependenciesOperation struct {
	Request types.MoveByDependenciesRequest
}

// sharedSymbolCandidate holds a symbol and the packages that reference it externally
type sharedSymbolCandidate struct {
	symbol              *types.Symbol
	pkg                 *types.Package
	referencingPackages []string
	targetFSPath        string
	targetImportPath    string
}

func (op *MoveByDependenciesOperation) Type() types.OperationType {
	return types.MoveByDependenciesOperation
}

func (op *MoveByDependenciesOperation) Description() string {
	return fmt.Sprintf("Move symbols by dependencies analysis in workspace %s", op.Request.Workspace)
}

func (op *MoveByDependenciesOperation) Validate(ws *types.Workspace) error {
	if op.Request.Workspace == "" {
		return fmt.Errorf("workspace path cannot be empty")
	}

	return nil
}

// Execute plans the dependency analysis. Moving symbols needs an engine and is
// done by DefaultEngine.MoveByDependencies.
func (op *MoveByDependenciesOperation) Execute(ws *types.Workspace) (*types.RefactoringPlan, error) {
	if !op.Request.AnalyzeOnly {
		return nil, fmt.Errorf("moving shared symbols is planned by the engine, not by Execute")
	}

	plan := &types.RefactoringPlan{
		Operations:    []types.Operation{op},
		Changes:       make([]types.Change, 0),
		AffectedFiles: make([]string, 0),
		Reversible:    true,
	}

	candidates := op.identifySharedSymbols(ws)

	packageCoupling := packageCouplingOf(ws, declaredSymbolCounts(ws))

	suggestedMoves := make([]types.SuggestedMove, 0, len(candidates))
	affectedPackagesSet := make(map[string]bool)
	var affectedSymbols []*types.Symbol

	for _, c := range candidates {
		from := c.pkg.ImportPath
		if from == "" {
			from = c.pkg.Path
		}

		to := c.targetImportPath
		if to == "" {
			to = c.targetFSPath
		}

		suggestedMoves = append(suggestedMoves, types.SuggestedMove{
			Symbol:              c.symbol.Name,
			FromPackage:         from,
			ToPackage:           to,
			Reason:              fmt.Sprintf("referenced by %d packages: %s", len(c.referencingPackages), strings.Join(c.referencingPackages, ", ")),
			ReferencingPackages: c.referencingPackages,
		})
		affectedPackagesSet[from] = true

		affectedSymbols = append(affectedSymbols, c.symbol)
	}

	var affectedPackages []string
	for pkg := range affectedPackagesSet {
		affectedPackages = append(affectedPackages, pkg)
	}

	sort.Strings(affectedPackages)

	plan.Impact = &types.ImpactAnalysis{
		SuggestedMoves:   suggestedMoves,
		PackageCoupling:  packageCoupling,
		AffectedPackages: affectedPackages,
		AffectedSymbols:  affectedSymbols,
	}

	return plan, nil
}

func (op *MoveByDependenciesOperation) identifySharedSymbols(ws *types.Workspace) []sharedSymbolCandidate {
	// Ensure dependencies are built
	if ws.Dependencies == nil {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		analyzer := analysis.NewDependencyAnalyzer(ws, logger)
		_ = analyzer.BuildDependencyGraph()
	}

	fileToPackage := buildFilePackageIndex(ws)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	resolver := analysis.NewSymbolResolver(ws, logger)
	idx := resolver.BuildReferenceIndex()

	targetFSPath := op.getTargetFSPath(ws)
	targetImportPath := op.getTargetImportPath(ws)

	var candidates []sharedSymbolCandidate

	for _, pkg := range ws.Packages {
		if pkg.Symbols == nil {
			continue
		}

		if targetFSPath != "" && filepath.Clean(pkg.Path) == filepath.Clean(targetFSPath) {
			continue
		}

		if isKeepInternal(pkg, op.Request.KeepInternal) {
			continue
		}

		for _, sym := range getAllExportedSymbols(pkg) {
			refs, err := resolver.FindReferencesIndexed(sym, idx)
			if err != nil || len(refs) == 0 {
				continue
			}

			// Collect distinct external referencing package identifiers
			externalSet := make(map[string]bool)

			for _, ref := range refs {
				refPkg := fileToPackage[ref.File]
				if refPkg == nil || refPkg == pkg {
					continue
				}

				pkgID := refPkg.ImportPath
				if pkgID == "" {
					pkgID = refPkg.Path
				}

				externalSet[pkgID] = true
			}

			if len(externalSet) < 2 {
				continue
			}

			refPkgs := make([]string, 0, len(externalSet))
			for pkgID := range externalSet {
				refPkgs = append(refPkgs, pkgID)
			}

			sort.Strings(refPkgs)
			candidates = append(candidates, sharedSymbolCandidate{
				symbol:              sym,
				pkg:                 pkg,
				referencingPackages: refPkgs,
				targetFSPath:        targetFSPath,
				targetImportPath:    targetImportPath,
			})
		}
	}

	slices.SortFunc(candidates, func(a, b sharedSymbolCandidate) int {
		return cmp.Or(strings.Compare(a.pkg.Path, b.pkg.Path), strings.Compare(a.symbol.Name, b.symbol.Name))
	})

	return candidates
}

func (op *MoveByDependenciesOperation) getTargetFSPath(ws *types.Workspace) string {
	if op.Request.MoveSharedTo != "" {
		return filepath.Join(ws.RootPath, op.Request.MoveSharedTo)
	}

	return ""
}

func (op *MoveByDependenciesOperation) getTargetImportPath(ws *types.Workspace) string {
	if op.Request.MoveSharedTo != "" && ws.Module != nil {
		return ws.Module.Path + "/" + op.Request.MoveSharedTo
	}

	return ""
}

// buildFilePackageIndex returns a map of absolute file path → Package for all files in the workspace.
func buildFilePackageIndex(ws *types.Workspace) map[string]*types.Package {
	index := make(map[string]*types.Package)

	for _, pkg := range ws.Packages {
		for _, f := range pkg.Files {
			index[f.Path] = pkg
		}

		for _, f := range pkg.TestFiles {
			index[f.Path] = pkg
		}
	}

	return index
}

// getAllExportedSymbols returns all exported symbols from a package's symbol table.
func getAllExportedSymbols(pkg *types.Package) []*types.Symbol {
	if pkg.Symbols == nil {
		return nil
	}
	var result []*types.Symbol

	for _, sym := range pkg.Symbols.Functions {
		if sym.Exported {
			result = append(result, sym)
		}
	}

	for _, sym := range pkg.Symbols.Types {
		if sym.Exported {
			result = append(result, sym)
		}
	}

	for _, sym := range pkg.Symbols.Variables {
		if sym.Exported {
			result = append(result, sym)
		}
	}

	for _, sym := range pkg.Symbols.Constants {
		if sym.Exported {
			result = append(result, sym)
		}
	}

	return result
}

// isKeepInternal returns true if the package path or import path has any keepInternal entry as a prefix.
func isKeepInternal(pkg *types.Package, keepInternal []string) bool {
	for _, prefix := range keepInternal {
		if strings.HasPrefix(pkg.Path, prefix) || strings.HasPrefix(pkg.ImportPath, prefix) {
			return true
		}
	}

	return false
}

// computeIncomingDeps returns a map of filesystem path → number of packages that import it.
func computeIncomingDeps(ws *types.Workspace) map[string]int {
	result := make(map[string]int)
	if ws.Dependencies == nil {
		return result
	}

	for _, importPaths := range ws.Dependencies.PackageImports {
		for _, importPath := range importPaths {
			toFSPath, ok := ws.ImportToPath[importPath]
			if ok {
				result[toFSPath]++
			}
		}
	}

	return result
}

// OrganizeByLayersOperation implements organizing packages by architectural layers
type OrganizeByLayersOperation struct {
	Request types.OrganizeByLayersRequest
}

func (op *OrganizeByLayersOperation) Type() types.OperationType {
	return types.OrganizeByLayersOperation
}

func (op *OrganizeByLayersOperation) Description() string {
	return fmt.Sprintf("Organize packages by architectural layers in workspace %s", op.Request.Workspace)
}

func (op *OrganizeByLayersOperation) Validate(ws *types.Workspace) error {
	if op.Request.Workspace == "" {
		return fmt.Errorf("workspace path cannot be empty")
	}

	return nil
}

func (op *OrganizeByLayersOperation) Execute(ws *types.Workspace) (*types.RefactoringPlan, error) {
	plan := &types.RefactoringPlan{
		Operations:    []types.Operation{op},
		Changes:       make([]types.Change, 0),
		AffectedFiles: make([]string, 0),
		Reversible:    true,
	}

	// Analyze packages and organize by layers
	if op.Request.ReorderImports {
		for _, pkg := range ws.Packages {
			for _, file := range pkg.Files {
				changes := op.reorderImportsByLayers(ws, file)

				plan.Changes = append(plan.Changes, changes...)
				if len(changes) > 0 {
					plan.AffectedFiles = append(plan.AffectedFiles, file.Path)
				}
			}
		}
	}

	// Generate layer organization report
	reportFile := filepath.Join(op.Request.Workspace, "layer_organization.md")

	previous, err := os.ReadFile(reportFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read the last report: %w", err)
	}

	plan.Changes = append(plan.Changes, types.Change{
		File:        reportFile,
		End:         len(previous),
		OldText:     string(previous),
		NewText:     op.generateLayerReport(ws),
		Description: "Generate layer organization report",
	})

	plan.AffectedFiles = append(plan.AffectedFiles, reportFile)

	return plan, nil
}

// reorderImportsByLayers replaces the import declarations of file by one with a
// group per tier: 0 stdlib, 1 external, 2 infrastructure, 3 domain, 4 application.
func (op *OrganizeByLayersOperation) reorderImportsByLayers(ws *types.Workspace, file *types.File) []types.Change {
	if file.AST == nil || len(file.AST.Imports) < 2 {
		return nil
	}

	content := string(file.OriginalContent)

	block, ok := arrangeImports(content, func(importPath string) ImportGroup { return op.importTier(ws, importPath) })
	if !ok || content[block.start:block.end] == block.text {
		return nil
	}

	return []types.Change{{
		File:        file.Path,
		Start:       block.start,
		End:         block.end,
		OldText:     content[block.start:block.end],
		NewText:     block.text,
		Description: "Reorder imports by architectural layers",
		KeepImports: true,
	}}
}

func (op *OrganizeByLayersOperation) importTier(ws *types.Workspace, importPath string) ImportGroup {
	if ws.Module != nil {
		rel, ok := strings.CutPrefix(importPath, ws.Module.Path+"/")
		if ok || importPath == ws.Module.Path {
			switch op.classifyPackage(rel) {
			case "Infrastructure":
				return 2
			case "Domain":
				return 3
			case "Application":
				return 4
			}

			return 1 // project-local but unclassified → treat as external tier
		}
	}

	return classifyImport(importPath, "", nil)
}

func (op *OrganizeByLayersOperation) generateLayerReport(ws *types.Workspace) string {
	var report strings.Builder

	report.WriteString("# Layer Organization Report\n\n")
	report.WriteString("## Architectural Layers\n\n")

	if op.Request.DomainLayer != "" {
		fmt.Fprintf(&report, "**Domain Layer**: %s\n", op.Request.DomainLayer)
	}

	if op.Request.InfrastructureLayer != "" {
		fmt.Fprintf(&report, "**Infrastructure Layer**: %s\n", op.Request.InfrastructureLayer)
	}

	if op.Request.ApplicationLayer != "" {
		fmt.Fprintf(&report, "**Application Layer**: %s\n", op.Request.ApplicationLayer)
	}

	report.WriteString("\n## Package Classification\n\n")

	for _, dir := range slices.Sorted(maps.Keys(ws.Packages)) {
		rel, err := filepath.Rel(ws.RootPath, dir)
		if err != nil {
			rel = dir
		}

		rel = filepath.ToSlash(rel)

		layer := op.classifyPackage(rel)
		if layer != "Unclassified" {
			layer += " Layer"
		}

		fmt.Fprintf(&report, "- `%s` → %s\n", rel, layer)
	}

	return report.String()
}

// classifyPackage returns the layer of a folder relative to the workspace root.
func (op *OrganizeByLayersOperation) classifyPackage(rel string) string {
	switch {
	case inLayer(rel, op.Request.DomainLayer):
		return "Domain"
	case inLayer(rel, op.Request.InfrastructureLayer):
		return "Infrastructure"
	case inLayer(rel, op.Request.ApplicationLayer):
		return "Application"
	}

	return "Unclassified"
}

// inLayer reports whether the folder rel is layer or inside it. A layer that
// was not given holds nothing.
func inLayer(rel, layer string) bool {
	layer = strings.Trim(layer, "/")
	return layer != "" && (rel == layer || strings.HasPrefix(rel, layer+"/"))
}

func importPathOf(ws *types.Workspace, fsPath string) string {
	pkg := ws.Packages[fsPath]
	if pkg != nil && pkg.ImportPath != "" {
		return pkg.ImportPath
	}

	rel, err := filepath.Rel(ws.RootPath, fsPath)
	if err == nil {
		return filepath.ToSlash(rel)
	}

	return fsPath
}

// AnalyzeDependenciesOperation implements analyzing dependency flow
type AnalyzeDependenciesOperation struct {
	Request types.AnalyzeDependenciesRequest
}

func (op *AnalyzeDependenciesOperation) Type() types.OperationType {
	return types.AnalyzeDependenciesOperation
}

func (op *AnalyzeDependenciesOperation) Description() string {
	return fmt.Sprintf("Analyze dependencies in workspace %s", op.Request.Workspace)
}

func (op *AnalyzeDependenciesOperation) Validate(ws *types.Workspace) error {
	if op.Request.Workspace == "" {
		return fmt.Errorf("workspace path cannot be empty")
	}

	return nil
}

// Execute computes the dependency analysis into plan.Impact. It is read-only
// and produces no changes.
func (op *AnalyzeDependenciesOperation) Execute(ws *types.Workspace) (*types.RefactoringPlan, error) {
	plan := &types.RefactoringPlan{
		Operations:    []types.Operation{op},
		Changes:       make([]types.Change, 0),
		AffectedFiles: make([]string, 0),
		Reversible:    true,
	}

	ensureDependencyGraph(ws)

	impact := &types.ImpactAnalysis{PackageCoupling: packageCouplingOf(ws, declaredSymbolCounts(ws))}
	if op.Request.DetectBackwardsDeps {
		impact.BackwardsDependencies = detectBackwardsDependencies(ws)
	}

	if op.Request.SuggestMoves {
		impact.SuggestedMoves = op.generateSuggestedMoves(ws)
	}

	plan.Impact = impact

	return plan, nil
}

// ensureDependencyGraph builds ws.Dependencies when it is missing.
func ensureDependencyGraph(ws *types.Workspace) {
	if ws.Dependencies != nil {
		return
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	_ = analysis.NewDependencyAnalyzer(ws, logger).BuildDependencyGraph()
}

// packageCouplingOf returns import counts and symbol counts per package, keyed
// by filesystem path.
func packageCouplingOf(ws *types.Workspace, symbolCounts map[string]int) map[string]types.PackageCouplingInfo {
	incoming := computeIncomingDeps(ws)

	coupling := make(map[string]types.PackageCouplingInfo, len(ws.Packages))
	for fsPath := range ws.Packages {
		info := types.PackageCouplingInfo{IncomingDeps: incoming[fsPath], SymbolCount: symbolCounts[fsPath]}
		if ws.Dependencies != nil {
			info.OutgoingDeps = len(ws.Dependencies.PackageImports[fsPath])
		}

		coupling[fsPath] = info
	}

	return coupling
}

// The layers of packageTier, outermost first. The short names are tied to the
// edge of a word, so that neither "rapid" nor "score" names a layer.
var (
	outerLayer  = regexp.MustCompile(`handler|controller|http|\bapi|api\b|grpc|infra|adapter|repository|persistence|delivery|transport`)
	middleLayer = regexp.MustCompile(`service|usecase|application|(^|/)app/`)
	innerLayer  = regexp.MustCompile(`domain|\bcore|model|entity`)
)

// packageTier returns a numeric tier for an import path based on naming conventions:
//
//	-1 = unclassified, 0 = inner (domain/core/model), 1 = middle (service/usecase),
//	2 = outer (handler/http/infra/repository/…)
//
// A workspace package is classified by its directory below the workspace root.
func packageTier(ws *types.Workspace, importPath string) int {
	name := importPath

	dir, ok := ws.ImportToPath[importPath]
	if ok {
		rel, err := filepath.Rel(ws.RootPath, dir)
		if err == nil {
			name = filepath.ToSlash(rel)
		}
	}

	// An underscore separates words here but not for \b.
	name = strings.ReplaceAll(strings.ToLower(name), "_", "-")

	switch {
	case outerLayer.MatchString(name):
		return 2
	case middleLayer.MatchString(name):
		return 1
	case innerLayer.MatchString(name):
		return 0
	default:
		return -1
	}
}

func detectBackwardsDependencies(ws *types.Workspace) []types.BackwardDependency {
	deps := []types.BackwardDependency{}
	if ws.Dependencies == nil {
		return deps
	}

	for fromFSPath, importPaths := range ws.Dependencies.PackageImports {
		fromPkg, ok := ws.Packages[fromFSPath]
		if !ok {
			continue
		}

		fromTier := packageTier(ws, fromPkg.ImportPath)
		if fromTier < 0 {
			continue
		}

		for _, importPath := range importPaths {
			toTier := packageTier(ws, importPath)
			if toTier <= fromTier {
				continue
			}

			from := fromPkg.ImportPath
			if from == "" {
				from = fromPkg.Path
			}

			deps = append(deps, types.BackwardDependency{
				From:   from,
				To:     importPath,
				Reason: fmt.Sprintf("inner layer (tier %d) imports outer layer (tier %d)", fromTier, toTier),
			})
		}
	}

	return deps
}

func (op *AnalyzeDependenciesOperation) generateSuggestedMoves(ws *types.Workspace) []types.SuggestedMove {
	fileToPackage := buildFilePackageIndex(ws)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	resolver := analysis.NewSymbolResolver(ws, logger)
	idx := resolver.BuildReferenceIndex()

	moves := []types.SuggestedMove{}

	for _, pkg := range ws.Packages {
		if pkg.Symbols == nil {
			continue
		}

		for _, sym := range getAllExportedSymbols(pkg) {
			refs, err := resolver.FindReferencesIndexed(sym, idx)
			if err != nil || len(refs) == 0 {
				continue
			}

			externalSet := make(map[string]bool)

			for _, ref := range refs {
				refPkg := fileToPackage[ref.File]
				if refPkg == nil || refPkg == pkg {
					continue
				}

				pkgID := refPkg.ImportPath
				if pkgID == "" {
					pkgID = refPkg.Path
				}

				externalSet[pkgID] = true
			}

			if len(externalSet) < 2 {
				continue
			}

			from := pkg.ImportPath
			if from == "" {
				from = pkg.Path
			}

			referrers := slices.Sorted(maps.Keys(externalSet))
			moves = append(moves, types.SuggestedMove{
				Symbol:              sym.Name,
				FromPackage:         from,
				ToPackage:           "pkg/shared",
				Reason:              fmt.Sprintf("referenced by %d packages: %s", len(referrers), strings.Join(referrers, ", ")),
				ReferencingPackages: referrers,
			})
		}
	}

	sort.Slice(moves, func(i, j int) bool {
		if moves[i].FromPackage != moves[j].FromPackage {
			return moves[i].FromPackage < moves[j].FromPackage
		}

		return moves[i].Symbol < moves[j].Symbol
	})

	return moves
}
