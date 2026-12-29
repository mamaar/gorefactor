package analysis

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/token"
	gotypes "go/types"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/tools/go/packages"

	"github.com/mamaar/gorefactor/pkg/types"
)

// Parser handles Go code parsing and AST management
type GoParser struct {
	fileSet  *token.FileSet
	logger   *slog.Logger
	importer *workspaceImporter

	buildConfig BuildConfig
	sources     *SourceTree

	// checkMu serializes whole type-checking sessions. It is acquired by the
	// exported entry points (EnsureTypeChecked, TypeCheckPackage) and held for
	// the entire recursive check, including the go/types.Config.Check call. The
	// nested path — workspaceImporter.Import reaching a dependency — calls
	// typeCheckLocked directly and must NOT re-acquire it, which is what keeps
	// the recursion from deadlocking on a non-reentrant mutex.
	//
	// Serializing whole sessions is deliberate. Type-checking is expensive but
	// memoized, so contention is paid once per package; the alternative (letting
	// two goroutines check overlapping dependency closures at once) cannot
	// distinguish "this package is on my own call stack" — a real cycle, which
	// must be broken with a placeholder — from "another goroutine is checking
	// it", where a placeholder would be silently wrong. MCP handlers only take a
	// read lock on the surrounding workspace state, so concurrent requests do
	// reach here. Handing back a placeholder in that case would let a dependent
	// type-check against an empty package and then memoize that degraded result
	// permanently.
	checkMu sync.Mutex

	// typeCheckInProgress marks the packages on the current check session's call
	// stack, so Import can break an in-progress cycle. Guarded by checkMu rather
	// than mu: only the single goroutine holding a session ever touches it, so
	// membership now means exactly "on my own stack" and nothing else.
	typeCheckInProgress map[*types.Package]bool

	// deferredExternal holds the packages whose external tests wait for the
	// outermost check of the session to end. Guarded by checkMu.
	deferredExternal []externalTests

	// checkStack holds the packages whose files go/types is checking right
	// now, innermost last; the top is the importing package of any Import
	// call. Guarded by checkMu.
	checkStack []*types.Package

	// mu guards reads and writes of the per-package type-check result fields
	// (TypesChecked/TypesPkg/TypesInfo/TypesErr). These are read by callers that
	// hold no session — the EnsureTypeChecked fast path, and consumers walking
	// ws.Packages — so the writes at the end of a session must still synchronize
	// with them. It is only ever held for those short field accesses; a session
	// may acquire mu while holding checkMu, never the reverse.
	mu sync.Mutex

	// merging holds the checked packages whose external tests the running
	// session has yet to merge into their TypesInfo. Guarded by mu.
	merging map[*types.Package]bool

	// typeCheckHook, if set, is invoked once per package each time
	// TypeCheckPackage actually performs a check (i.e. passes both the
	// TypesChecked memo guard and the in-progress/cycle guard). Used by tests
	// to count real check attempts without adding public API surface.
	typeCheckHook func(pkg *types.Package)

	// checkPassHook, if set, is invoked for every go/types pass over pkg's files.
	checkPassHook func(pkg *types.Package)

	// partial keeps files with syntax errors and test files with type errors,
	// which the refactoring tools must not plan edits in.
	partial bool

	// modules is what types.Workspace.Modules of the projected workspace holds.
	modules map[string]string

	// loadPackages stands in for packages.Load in tests.
	loadPackages func(cfg *packages.Config, patterns ...string) ([]*packages.Package, error)
}

// NewParser returns a parser for the host build configuration with an empty
// source tree of its own, for use outside a WorkspaceSet.
func NewParser(logger *slog.Logger) *GoParser {
	return newViewParser(logger, NewSourceTree(token.NewFileSet()), DefaultBuildConfig())
}

// newViewParser returns a parser that selects files from tree under cfg.
func newViewParser(logger *slog.Logger, tree *SourceTree, cfg BuildConfig) *GoParser {
	return &GoParser{fileSet: tree.fset, logger: logger, buildConfig: cfg, sources: tree, loadPackages: packages.Load}
}

// ErrNoPackage reports that a directory has .go files but none usable under the
// parser's build config.
var ErrNoPackage = errors.New("no usable package")

// ParsePackage builds the package in dir from the files that match the parser's
// build config. It returns ErrNoPackage when dir has .go files but none usable
// under that config.
func (p *GoParser) ParsePackage(dir string) (*types.Package, error) {
	err := p.sources.AddDir(dir)
	if err != nil {
		return nil, &types.RefactorError{
			Type:    types.FileSystemError,
			Message: fmt.Sprintf("failed to parse package: %v", err),
			File:    dir,
			Cause:   err,
		}
	}

	srcs := p.sources.Dir(dir)
	if len(srcs) == 0 {
		return nil, &types.RefactorError{
			Type:    types.ParseError,
			Message: "no non-test Go files found in package",
			File:    dir,
		}
	}

	pkg := &types.Package{
		Dir:       dir,
		Files:     make(map[string]*types.File),
		TestFiles: make(map[string]*types.File),
		Imports:   make([]string, 0),
	}

	for _, src := range srcs {
		if p.admits(src) {
			p.addSource(pkg, src)
		} else {
			addIgnored(pkg, src)
		}
	}

	collectImports(pkg)
	p.namePackage(pkg)

	if pkg.Name == "" {
		return nil, ErrNoPackage
	}

	return pkg, nil
}

// ProjectFile re-evaluates whether the recorded file at path belongs in pkg
// under the build config and updates pkg to match. It reports whether the
// file was or is a member, i.e. whether pkg needs re-evaluating.
func (p *GoParser) ProjectFile(pkg *types.Package, path string) bool {
	name := filepath.Base(path)
	_, wasFile := pkg.Files[name]
	_, wasTest := pkg.TestFiles[name]
	delete(pkg.Files, name)
	delete(pkg.TestFiles, name)
	delete(pkg.IgnoredFiles, name)

	src := p.sources.File(path)

	admitted := src != nil && p.admits(src)
	if admitted {
		p.addSource(pkg, src)
	} else if src != nil {
		addIgnored(pkg, src)
	}

	if wasFile || wasTest || admitted {
		collectImports(pkg)
		p.namePackage(pkg)

		return true
	}

	return false
}

// addIgnored records a file the build leaves out, unless the go tool does not
// list it either.
func addIgnored(pkg *types.Package, src *SourceFile) {
	if strings.HasPrefix(src.Name, "_") || strings.HasPrefix(src.Name, ".") {
		return
	}

	if pkg.IgnoredFiles == nil {
		pkg.IgnoredFiles = make(map[string]*types.File)
	}

	pkg.IgnoredFiles[src.Name] = newFile(pkg, src)
}

func newFile(pkg *types.Package, src *SourceFile) *types.File {
	return &types.File{
		Path:            src.Path,
		Package:         pkg,
		AST:             src.AST,
		OriginalContent: src.Content,
		Generated:       src.Generated,
	}
}

// otherFiles lists the non-Go sources in dir, by the go tool's extensions.
func (p *GoParser) otherFiles(dir string) (built, ignored []string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("list other files: %w", err)
	}

	ctx := p.buildConfig.context()

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") {
			continue
		}

		switch filepath.Ext(name) {
		case ".c", ".cc", ".cpp", ".cxx", ".m", ".h", ".hh", ".hpp", ".hxx", ".f", ".F", ".for", ".f90", ".s", ".S", ".sx", ".swig", ".swigcxx", ".syso":
		default:
			continue
		}

		match, err := ctx.MatchFile(dir, name)
		if err != nil {
			return nil, nil, fmt.Errorf("list other files: %w", err)
		}

		if match {
			built = append(built, filepath.Join(dir, name))
		} else {
			ignored = append(ignored, filepath.Join(dir, name))
		}
	}

	return built, ignored, nil
}

// addSource adds src to pkg as a test or non-test file.
func (p *GoParser) addSource(pkg *types.Package, src *SourceFile) {
	file := newFile(pkg, src)
	if strings.HasSuffix(src.Name, "_test.go") {
		pkg.TestFiles[src.Name] = file
		return
	}

	pkg.Files[src.Name] = file
}

// namePackage names pkg after its first non-test file, or after its first test
// file, with any _test suffix trimmed, when it has no other.
func (p *GoParser) namePackage(pkg *types.Package) {
	files, suffix := pkg.Files, ""
	if len(files) == 0 {
		files, suffix = pkg.TestFiles, "_test"
	}

	names := slices.Sorted(maps.Keys(files))
	if len(names) == 0 {
		return
	}

	pkg.Name = strings.TrimSuffix(files[names[0]].AST.Name.Name, suffix)
	pkg.Path = p.inferPackagePath(pkg.Dir, pkg.Name)
}

// collectImports sets pkg.Imports to the distinct imports of its non-test
// files, in file-name order.
func collectImports(pkg *types.Package) {
	pkg.Imports = make([]string, 0)
	for _, name := range slices.Sorted(maps.Keys(pkg.Files)) {
		for _, imp := range pkg.Files[name].AST.Imports {
			importPath := strings.Trim(imp.Path.Value, "\"")
			if !contains(pkg.Imports, importPath) {
				pkg.Imports = append(pkg.Imports, importPath)
			}
		}
	}
}

// admits reports whether src parsed cleanly, or well enough to name its
// package under partial, and matches the build config.
func (p *GoParser) admits(src *SourceFile) bool {
	if src.Err != nil && (!p.partial || !src.namesPackage()) {
		p.logger.Debug("skipping unparsable file", "path", src.Path, "err", src.Err)
		return false
	}

	return p.buildConfig.MatchesFile(src)
}

func absWorkspaceRoot(rootPath string) (string, error) {
	abs, err := filepath.Abs(rootPath)
	if err != nil {
		return "", &types.RefactorError{
			Type:    types.FileSystemError,
			Message: fmt.Sprintf("failed to get absolute path for workspace: %v", err),
			File:    rootPath,
		}
	}

	return abs, nil
}

func loadSources(loadTree func(string) error, absRoot string) error {
	err := loadTree(absRoot)
	if err != nil {
		return &types.RefactorError{
			Type:    types.FileSystemError,
			Message: fmt.Sprintf("failed to parse workspace: %v", err),
			File:    absRoot,
			Cause:   err,
		}
	}

	return nil
}

// readModule returns the module declared by absRoot/go.mod, or nil without one.
func readModule(absRoot string) *types.Module {
	content, err := os.ReadFile(filepath.Join(absRoot, "go.mod"))
	if err != nil {
		return nil
	}

	return &types.Module{Path: modfile.ModulePath(content), GoMod: string(content)}
}

// projectWorkspace builds the workspace the build config selects from the
// source tree, without reading or parsing anything, and binds p's importer to it.
func (p *GoParser) projectWorkspace(absRoot string, module *types.Module) *types.Workspace {
	p.logger.Info("projecting workspace", "path", absRoot, "config", p.buildConfig.Key())

	workspace := &types.Workspace{
		RootPath:     absRoot,
		Packages:     make(map[string]*types.Package),
		ImportToPath: make(map[string]string),
		FileSet:      p.fileSet,
		BuildConfig:  p.buildConfig.Key(),
	}

	if module != nil {
		own := *module
		workspace.Module = &own
	}

	workspace.Modules = p.modules

	var pkgDirs []string

	for _, dir := range p.sources.Dirs() {
		if p.hasGoFiles(dir) {
			pkgDirs = append(pkgDirs, dir)
		}
	}

	proj := &packageProjector{parser: p, dirs: pkgDirs, next: make(chan int, len(pkgDirs)), results: make([]projectedPackage, len(pkgDirs))}
	for i := range pkgDirs {
		proj.next <- i
	}

	close(proj.next)

	var wg sync.WaitGroup
	for range workerCount(len(pkgDirs)) {
		wg.Go(proj.work)
	}

	wg.Wait()

	for i, res := range proj.results {
		if errors.Is(res.err, ErrNoPackage) {
			continue
		}

		if res.err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to parse package %s: %v\n", pkgDirs[i], res.err)
			continue
		}

		workspace.Packages[res.pkg.Path] = res.pkg
	}

	if workspace.Module != nil || workspace.Modules != nil {
		for fsPath, pkg := range workspace.Packages {
			importPath := computeImportPath(workspace, fsPath)
			pkg.ImportPath = importPath
			workspace.ImportToPath[importPath] = fsPath
		}
	}

	p.logger.Info("workspace projected", "packages", len(workspace.Packages), "module", workspace.Module)

	// One importer per workspace keeps stdlib type identities consistent across
	// all TypeCheckPackage calls.
	p.importer = &workspaceImporter{ws: workspace, fset: workspace.FileSet, parser: p}
	workspace.DependencyInterfaceMethods = p.importer.interfaceMethods
	workspace.OtherFiles = p.otherFiles
	workspace.BlankImport = p.sources.BlankImport

	return workspace
}

type projectedPackage struct {
	pkg *types.Package
	err error
}

// packageProjector builds the packages of dirs on several goroutines; each
// worker writes only its own slots of results.
type packageProjector struct {
	parser  *GoParser
	dirs    []string
	next    chan int
	results []projectedPackage
}

func (j *packageProjector) work() {
	for i := range j.next {
		pkg, err := j.parser.ParsePackage(j.dirs[i])
		j.results[i] = projectedPackage{pkg: pkg, err: err}
	}
}

// Helper functions

func (p *GoParser) inferPackagePath(dir, packageName string) string {
	// Return the absolute filesystem path for now
	// The proper import path will be computed after workspace parsing
	abs, err := filepath.Abs(dir)
	if err != nil {
		return packageName
	}

	return abs
}

// ComputeImportPath computes the Go import path for a package given its filesystem path.
func ComputeImportPath(ws *types.Workspace, fsPath string) string {
	return computeImportPath(ws, fsPath)
}

// computeImportPath computes the Go import path for a package given its filesystem path
func computeImportPath(ws *types.Workspace, fsPath string) string {
	root, module := ws.RootPath, ""
	if ws.Module != nil {
		module = ws.Module.Path
	}

	if ws.Modules != nil {
		root, module = moduleAround(ws.Modules, fsPath)
	}

	if module == "" {
		return ""
	}

	relPath, err := filepath.Rel(root, fsPath)
	if err != nil || relPath == "." {
		return module
	}

	return module + "/" + filepath.ToSlash(relPath)
}

// moduleAround returns the closest of modules at or above path, and its path.
func moduleAround(modules map[string]string, path string) (dir, module string) {
	for dir = path; ; dir = filepath.Dir(dir) {
		module, ok := modules[dir]
		if ok || dir == filepath.Dir(dir) {
			return dir, module
		}
	}
}

// hasGoFiles reports whether dir holds a file admitted by the build config.
func (p *GoParser) hasGoFiles(dir string) bool {
	return slices.ContainsFunc(p.sources.Dir(dir), p.admits)
}

func contains(slice []string, item string) bool {
	return slices.Contains(slice, item)
}

// EnsureTypeChecked runs type-checking on a package if it hasn't been done yet.
// This enables lazy/on-demand type-checking instead of eager upfront checking.
//
// Guards on TypesChecked, not TypesPkg != nil: go/types.Config.Check returns a
// populated package even when checking fails (see TypeCheckPackage), so
// TypesPkg is normally non-nil after a completed attempt regardless of
// success. Guarding on TypesPkg would treat "checked and failed" the same as
// "never checked" and re-run — and recursively re-run every dependency of —
// the check on every single call.
func (p *GoParser) EnsureTypeChecked(ws *types.Workspace, pkg *types.Package) {
	p.mu.Lock()
	ready := pkg.TypesChecked && !p.merging[pkg]
	p.mu.Unlock()

	if ready {
		return
	}

	p.TypeCheckPackage(ws, pkg)
}

// EnsureAllTypeChecked type-checks every package of ws, each after the packages
// its files import. A package reached while another is being checked gets a
// second build of it, which breaks the type identity of what crosses the two
// builds and leaves test files out; checking the imports first keeps that to
// the packages in a cycle through test files. The order is fixed: ties go by
// directory.
func (p *GoParser) EnsureAllTypeChecked(ws *types.Workspace) {
	_ = p.EnsureAllTypeCheckedContext(context.Background(), ws) // never ends
}

// EnsureAllTypeCheckedContext is EnsureAllTypeChecked, but checks no further
// package once ctx ends, and returns its error.
func (p *GoParser) EnsureAllTypeCheckedContext(ctx context.Context, ws *types.Workspace) error {
	return p.EnsureTypeCheckedInOrder(ctx, ws, slices.Sorted(maps.Keys(ws.Packages)))
}

// EnsureTypeCheckedInOrder is EnsureAllTypeCheckedContext for the packages at
// dirs and those they import.
func (p *GoParser) EnsureTypeCheckedInOrder(ctx context.Context, ws *types.Workspace, dirs []string) error {
	return p.EnsureTypeCheckedAlong(ctx, ws, ImportGraph(ws).Union(), dirs)
}

// EnsureTypeCheckedAlong is EnsureTypeCheckedInOrder for a caller that holds
// the union of ws's import graph.
func (p *GoParser) EnsureTypeCheckedAlong(ctx context.Context, ws *types.Workspace, imports map[string][]string, dirs []string) error {
	seen := make(map[string]bool, len(ws.Packages))

	var visit func(dir string)

	visit = func(dir string) {
		if seen[dir] {
			return
		}

		seen[dir] = true

		for _, dep := range imports[dir] {
			visit(dep)
		}

		if ctx.Err() == nil && ws.Packages[dir] != nil {
			p.EnsureTypeChecked(ws, ws.Packages[dir])
		}
	}

	for _, dir := range dirs {
		visit(dir)
	}

	return ctx.Err()
}

// InvalidateTypeCheck drops semantic data keyed by a package's current AST.
// Incremental workspace updates replace *ast.File nodes, so retaining the old
// go/types maps would make every lookup on the reparsed identifiers miss while
// TypesChecked incorrectly prevents a fresh check.
func (p *GoParser) InvalidateTypeCheck(pkg *types.Package) {
	if pkg == nil {
		return
	}

	if p.importer != nil {
		p.importer.prodCycles.Store(nil)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	pkg.TypesInfo = nil
	pkg.TypesPkg = nil
	pkg.ExternalTestTypesPkg = nil
	pkg.ExternalTestTypesInfo = nil
	pkg.TypesErr = nil
	pkg.ExcludedTestFiles = nil
	pkg.ProductionErrs = nil
	pkg.UnattributedTestErr = nil
	pkg.Errors = nil
	pkg.TypesChecked = false
}

// InvalidateImporters invalidates the type information of the packages at
// paths and of every package of ws that imports one of them, directly or not,
// together with their production-only packages.
//
// The invalidated set must stay closed under "imports": a package kept while
// one it imports is checked anew, or while the production-only package it was
// handed is dropped, would hold a second go/types package for one import path.
func (p *GoParser) InvalidateImporters(ws *types.Workspace, paths []string) {
	p.checkMu.Lock()
	defer p.checkMu.Unlock()

	for _, path := range slices.Concat(paths, Importers(ws, paths)) {
		pkg := ws.Packages[path]
		if pkg == nil {
			continue
		}

		if p.importer != nil {
			delete(p.importer.productionOnly, pkg)
		}

		p.InvalidateTypeCheck(pkg)
	}
}

// releaseTypeChecks invalidates every package of ws once no check session is
// running. The production-only packages go with them: one kept across a
// re-check would be a second, distinct copy of declarations checked anew.
func (p *GoParser) releaseTypeChecks(ws *types.Workspace) {
	p.checkMu.Lock()
	defer p.checkMu.Unlock()

	if p.importer != nil {
		p.importer.productionOnly = nil
		p.importer.prodCycles.Store(nil)
	}

	for _, pkg := range ws.Packages {
		p.InvalidateTypeCheck(pkg)
	}
}

// dropTypeInfo frees the type information of every package of ws. The packages
// stay marked as checked, with what the check recorded about their test files,
// until releaseTypeChecks.
func (p *GoParser) dropTypeInfo(ws *types.Workspace) {
	p.checkMu.Lock()
	defer p.checkMu.Unlock()

	if p.importer != nil {
		p.importer.productionOnly = nil
		p.importer.prodCycles.Store(nil)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	for _, pkg := range ws.Packages {
		pkg.TypesInfo = nil
		pkg.TypesPkg = nil
		pkg.ExternalTestTypesPkg = nil
		pkg.ExternalTestTypesInfo = nil
	}
}

// TypeCheckPackage runs go/types type-checking on a package.
// Results are stored in pkg.TypesInfo, pkg.TypesPkg and pkg.TypesErr, and
// pkg.TypesChecked is set once the attempt completes — on success AND on
// failure. Errors are logged but not returned — packages that fail
// type-checking still get their (partial) TypesInfo/TypesPkg stored so
// dependents can use best-effort results instead of falling back to nothing.
//
// Memoisation and re-entrancy: the check recurses into itself through
// workspaceImporter.Import for every workspace-local import encountered by
// go/types.Config.Check. Two guards make that safe:
//   - pkg.TypesChecked (set at the very end) stops a package from ever being
//     checked twice.
//   - p.typeCheckInProgress (set for the duration of one call) closes an
//     in-progress cycle: the check folds in-package _test.go files into the
//     same pass (see below), so "A_test.go imports B, B imports A" is
//     reachable even though Go forbids import cycles outside tests. When that
//     happens, Import (not this function) breaks the cycle by handing
//     go/types a placeholder package instead of recursing back in here.
//
// TypeCheckPackage is the exported entry point and takes the session lock.
// Callers already inside a session (Import) use typeCheckLocked instead.
func (p *GoParser) TypeCheckPackage(ws *types.Workspace, pkg *types.Package) {
	p.checkMu.Lock()
	defer p.checkMu.Unlock()

	p.typeCheckLocked(ws, pkg)
}

// typeCheckLocked performs the actual check. It requires p.checkMu to be held,
// which makes p.typeCheckInProgress private to this goroutine and lets the
// in-progress marker mean precisely "on my own call stack".
func (p *GoParser) typeCheckLocked(ws *types.Workspace, pkg *types.Package) {
	p.mu.Lock()
	checked := pkg.TypesChecked
	p.mu.Unlock()

	if checked {
		return
	}

	if p.typeCheckInProgress == nil {
		p.typeCheckInProgress = make(map[*types.Package]bool)
	}

	if p.typeCheckInProgress[pkg] {
		// Already being checked further up this same call stack (a cycle
		// reached through in-package test files). Import's placeholder
		// handles the recursive import; there is nothing more to do here.
		return
	}

	p.typeCheckInProgress[pkg] = true
	defer delete(p.typeCheckInProgress, pkg)

	if p.typeCheckHook != nil {
		p.typeCheckHook(pkg)
	}

	// Include in-package test files so identifiers declared or used in _test.go
	// land in Defs/Uses. Without them, object-identity lookups (FindMemberReferences)
	// silently miss every test-file reference. External test packages (package x_test)
	// carry a different package name and cannot be checked in the same pass.
	files := productionASTs(pkg)

	inPackage, external := testASTs(pkg, pkg.Name)
	if len(files) == 0 && len(inPackage) == 0 {
		// A package of external test files only: they are its own check, since
		// there is nothing for them to merge into.
		inPackage, external = external, nil
	}

	res := p.checkSheddingTests(ws, pkg, files, inPackage)
	if res.err != nil {
		p.logger.Debug("type-checking failed (falling back to AST inference)", "package", pkg.ImportPath, "err", res.err)
	}

	p.mu.Lock()
	// go/types.Config.Check returns a non-nil, Complete() package even on
	// error (partial results from whatever it managed to resolve), so store
	// it unconditionally — dependents can use best-effort info instead of
	// nothing at all.
	pkg.TypesPkg = res.pkg
	pkg.ExternalTestTypesPkg = nil
	pkg.ExternalTestTypesInfo = nil
	pkg.TypesInfo = res.info
	pkg.TypesErr = res.err
	pkg.ExcludedTestFiles = res.excluded
	pkg.ProductionErrs = res.production
	pkg.UnattributedTestErr = res.unattributed
	pkg.Errors = res.all
	pkg.TypesChecked = true

	if len(external) > 0 {
		if p.merging == nil {
			p.merging = make(map[*types.Package]bool)
		}

		p.merging[pkg] = true
	}
	p.mu.Unlock()

	// pkg's own combined (production + in-package test) check is complete.
	// Clear typeCheckInProgress for it now, explicitly, rather than waiting
	// for this function's own deferred delete: an external test package
	// (package foo_test, checked next) almost always imports pkg itself —
	// that is the whole reason such a file exists — and it must resolve to
	// the real, just-completed check above. Left set, Import would wrongly
	// treat pkg as still on the stack and hand back the narrower
	// production-only rescue view (see Import's in-progress branch) for a
	// plain, non-cyclic self-import. delete on an absent key is a no-op, so
	// running this again via the deferred delete below is harmless.
	delete(p.typeCheckInProgress, pkg)

	p.deferredExternal = append(p.deferredExternal, externalTests{pkg: pkg, tests: external})
	if len(p.typeCheckInProgress) == 0 {
		p.checkDeferredExternal(ws)
	}
}

// externalTests is the external test files of a package whose check awaits
// the end of the session.
type externalTests struct {
	pkg   *types.Package
	tests []testAST
}

// checkDeferredExternal checks the external tests of the packages checked
// during this session, which imports can add to while it runs. They wait for
// the session's outermost package: checked inside the check of a package that
// they import, they would hand it and the packages importing it to each other
// as a second build, one that go test never makes.
func (p *GoParser) checkDeferredExternal(ws *types.Workspace) {
	for len(p.deferredExternal) > 0 {
		next := p.deferredExternal[0]
		p.deferredExternal = p.deferredExternal[1:]

		p.checkExternalTestPackage(ws, next.pkg, next.tests)

		p.mu.Lock()
		delete(p.merging, next.pkg)
		p.mu.Unlock()
	}
}

// productionASTs returns the parsed non-test files of pkg in file-name order.
func productionASTs(pkg *types.Package) []*ast.File {
	var files []*ast.File

	for _, name := range slices.Sorted(maps.Keys(pkg.Files)) {
		f := pkg.Files[name]
		if f.AST != nil {
			files = append(files, f.AST)
		}
	}

	return files
}

// productionFiles returns the non-test files of pkg among asts, by name.
func productionFiles(pkg *types.Package, asts []*ast.File) []testAST {
	var files []testAST

	for name, f := range pkg.Files {
		if f.AST != nil && slices.Contains(asts, f.AST) {
			files = append(files, testAST{name: name, ast: f.AST})
		}
	}

	return files
}

// testAST is a parsed file under its key in Package.TestFiles or Package.Files.
type testAST struct {
	name string
	ast  *ast.File
}

// testASTs splits pkg's parsed test files, in file-name order, into those
// declaring pkgName and those declaring another package.
func testASTs(pkg *types.Package, pkgName string) (inPackage, external []testAST) {
	for _, name := range slices.Sorted(maps.Keys(pkg.TestFiles)) {
		f := pkg.TestFiles[name]
		switch {
		case f.AST == nil:
		case f.AST.Name.Name == pkgName:
			inPackage = append(inPackage, testAST{name: name, ast: f.AST})
		default:
			external = append(external, testAST{name: name, ast: f.AST})
		}
	}

	return inPackage, external
}

// testCheck is the outcome of checking files together with the test files
// that type-check alongside them.
type testCheck struct {
	pkg  *gotypes.Package
	info *gotypes.Info
	err  error // first error of the last pass

	excluded     map[string]error
	unattributed error
	// production holds the first error of the last pass in each non-test file.
	production map[string]error
	// all holds the errors of the first pass.
	all []gotypes.Error
}

// checkSheddingTests checks base together with tests, drops the test files
// that carry errors and checks again, at most maxTestExclusionPasses times.
// A test file broken only by the loss of a dropped one is dropped in the next
// pass with its own error. If test files still carry errors after the last
// pass, all remaining ones are dropped and the first such error is unattributed.
func (p *GoParser) checkSheddingTests(ws *types.Workspace, pkg *types.Package, base []*ast.File, tests []testAST) testCheck {
	var res testCheck

	for pass := 0; ; pass++ {
		files := slices.Clone(base)
		for _, t := range tests {
			files = append(files, t.ast)
		}

		if len(files) == 0 {
			res.pkg, res.info, res.err = nil, nil, nil
			return res
		}

		errs := &typeErrors{}
		res.pkg, res.info, res.err = p.checkFiles(ws, pkg, files, errs)

		if pass == 0 {
			res.all = errs.errs
		}

		bad := errs.firstPerFile(ws.FileSet, tests)
		if len(bad) == 0 || p.partial {
			res.production = errs.firstPerFile(ws.FileSet, productionFiles(pkg, base))
			return res
		}

		if pass == maxTestExclusionPasses {
			res.unattributed = firstTestError(tests, bad)
			p.logger.Debug("test files still fail after dropping those with errors, dropping all",
				"package", pkg.ImportPath, "err", res.unattributed)
		}

		tests = res.drop(tests, bad)
	}
}

// drop records the tests named in bad as excluded, or every test once the
// check is unattributed, and returns the tests that stay.
func (c *testCheck) drop(tests []testAST, bad map[string]error) []testAST {
	if c.excluded == nil {
		c.excluded = make(map[string]error)
	}
	var kept []testAST

	for _, t := range tests {
		err, isBad := bad[t.name]
		switch {
		case isBad:
			c.excluded[t.name] = err
		case c.unattributed != nil:
			c.excluded[t.name] = c.unattributed
		default:
			kept = append(kept, t)
		}
	}

	return kept
}

// firstTestError returns the error of the first test, in order, that has one.
func firstTestError(tests []testAST, bad map[string]error) error {
	for _, t := range tests {
		err, ok := bad[t.name]
		if ok {
			return fmt.Errorf("first test error: %w", err)
		}
	}

	return nil
}

// typeErrors collects the errors go/types reports during one check.
type typeErrors struct {
	errs []gotypes.Error
}

func (c *typeErrors) add(err error) {
	terr, ok := errors.AsType[gotypes.Error](err)
	if ok {
		c.errs = append(c.errs, terr)
	}
}

// firstPerFile returns, for each of tests that an error is located in, the
// first such error by position. Continuation lines of an error, which point
// at related declarations in other files, are not counted.
func (c *typeErrors) firstPerFile(fset *token.FileSet, tests []testAST) map[string]error {
	names := make(map[*token.File]string, len(tests))
	for _, t := range tests {
		names[fset.File(t.ast.Package)] = t.name
	}

	first := make(map[string]gotypes.Error)

	for _, e := range c.errs {
		if !e.Pos.IsValid() || strings.HasPrefix(e.Msg, "\t") {
			continue
		}

		name, ok := names[fset.File(e.Pos)]
		if !ok {
			continue
		}

		prev, seen := first[name]
		if !seen || e.Pos < prev.Pos {
			first[name] = e
		}
	}

	out := make(map[string]error, len(first))
	for name, e := range first {
		out[name] = e
	}

	return out
}

// checkExternalTestPackage type-checks pkg's external test files — files
// declaring `package <pkgName>_test`, which is a different package name
// than pkg's own despite living in the same directory — as their own,
// separate compilation unit, the way `go test` itself does: nothing ever
// imports an external test package, so it is checked purely for its own
// Defs/Uses, never stored as anything importable.
//
// Called only from typeCheckLocked, after pkg's own in-progress marker has
// already been cleared (see that call site) so that this file set's own
// import of pkg — the near-universal reason an external test package
// exists — resolves to pkg's real, complete check rather than the
// production-only rescue view Import hands to a genuinely in-progress
// package.
//
// The resulting Defs/Uses/Types are also merged into pkg.TypesInfo so every consumer
// that already reads pkg.TypesInfo for pkg.TestFiles (BuildReferenceIndex
// chief among them, since it does not distinguish in-package from external
// test files) sees these identifiers exactly the way it already sees
// in-package ones. The merge is safe because the Info maps are keyed by
// AST node pointers drawn from disjoint file sets — nothing in pkg's own
// combined check can share a key with a file checked here.
//
// External test files that carry errors are excluded like in-package ones and
// recorded in the same per-file record.
func (p *GoParser) checkExternalTestPackage(ws *types.Workspace, pkg *types.Package, tests []testAST) {
	if len(tests) == 0 {
		return
	}

	// checkFiles labels the result with pkg.ImportPath. That is harmless:
	// nothing imports the result, which is kept only as ExternalTestTypesPkg,
	// and go/types checks package-name consistency among the files of one
	// Check() call, not against that path.
	res := p.checkSheddingTests(ws, pkg, nil, tests)
	if res.err != nil {
		p.logger.Debug("external test package type-checking failed", "package", pkg.ImportPath, "err", res.err)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	pkg.Errors = append(slices.Clip(pkg.Errors), res.all...)

	if len(res.excluded) > 0 {
		// A fresh map: readers may already hold the one published above.
		excluded := maps.Clone(pkg.ExcludedTestFiles)
		if excluded == nil {
			excluded = make(map[string]error, len(res.excluded))
		}

		maps.Copy(excluded, res.excluded)
		pkg.ExcludedTestFiles = excluded
	}

	if pkg.UnattributedTestErr == nil {
		pkg.UnattributedTestErr = res.unattributed
	}

	if res.info == nil || pkg.TypesInfo == nil {
		// Every external test file was excluded, or pkg's own check had
		// nowhere to merge into.
		return
	}

	pkg.ExternalTestTypesPkg = res.pkg
	if res.err == nil {
		pkg.ExternalTestTypesInfo = res.info
	}

	maps.Copy(pkg.TypesInfo.Defs, res.info.Defs)
	maps.Copy(pkg.TypesInfo.Uses, res.info.Uses)
	maps.Copy(pkg.TypesInfo.Types, res.info.Types)
	maps.Copy(pkg.TypesInfo.Implicits, res.info.Implicits)
	maps.Copy(pkg.TypesInfo.Scopes, res.info.Scopes)
	maps.Copy(pkg.TypesInfo.Instances, res.info.Instances)
}

// BindWorkspace attaches p to ws as ws's workspace importer, without going
// through a WorkspaceSet. It exists for one-off type-checking sessions that
// need TypeCheckPackage's exact package-resolution logic (workspace-local
// lookup, then the go/packages-backed external-module fallback, then
// importer.Default()) against a *types.Workspace some other GoParser already
// parsed — most notably pkg/refactor.VerifyPlanTypesWithImporter, which type-checks
// throwaway in-memory copies of a package's files and must not touch the
// GoParser that owns ws's cached TypesChecked/TypesInfo state. Safe to call
// on a fresh GoParser; overwrites any importer p already had.
func (p *GoParser) BindWorkspace(ws *types.Workspace) {
	p.importer = &workspaceImporter{ws: ws, fset: ws.FileSet, parser: p}
}

// Importer exposes p's workspace importer as a go/types.Importer. It exists
// for callers that need to drive their own go/types.Config — most notably
// pkg/refactor.VerifyPlanTypesWithImporter, which needs a custom Config.Error that
// collects every error instead of Config.Check's default of stopping (or, as
// checkFiles below does, silently discarding) after the first — so they can
// reuse the same import-resolution logic as checkFiles without duplicating
// workspaceImporter. It is safe for concurrent use with type-checking. Returns
// nil if p has not been attached to a workspace yet via a WorkspaceSet or
// BindWorkspace.
func (p *GoParser) Importer() gotypes.Importer {
	if p.importer == nil {
		return nil
	}

	return sessionImporter{p}
}

// sessionImporter runs each import in a type-check session of its own.
type sessionImporter struct{ p *GoParser }

func (s sessionImporter) Import(path string) (*gotypes.Package, error) {
	s.p.checkMu.Lock()
	defer s.p.checkMu.Unlock()

	return s.p.importer.Import(path)
}

// NewTypesConfig returns the go/types.Config used for every workspace
// type-check. FakeImportC makes cgo files check cleanly; C.x expressions get
// no type information and never appear in Info.Uses. goVersion is the language
// version of the package's module, as PackageGoVersion returns it ("go1.22");
// empty means unrestricted and leaves Info.FileVersions empty.
func NewTypesConfig(importer gotypes.Importer, goVersion string, onError func(error)) gotypes.Config {
	return gotypes.Config{
		Importer:    importer,
		Error:       onError,
		FakeImportC: true,
		GoVersion:   goVersion,
	}
}

// maxTestExclusionPasses bounds how often the test files that carry errors
// are dropped and the rest checked again.
const maxTestExclusionPasses = 3

// checkFiles runs go/types over the given file set, returning the populated Info
// even when checking fails (go/types fills it in partially on error).
// Every error go/types reports is added to errs.
func (p *GoParser) checkFiles(ws *types.Workspace, pkg *types.Package, files []*ast.File, errs *typeErrors) (*gotypes.Package, *gotypes.Info, error) {
	if p.checkPassHook != nil {
		p.checkPassHook(pkg)
	}

	p.checkStack = append(p.checkStack, pkg)
	defer func() { p.checkStack = p.checkStack[:len(p.checkStack)-1] }()

	conf := NewTypesConfig(p.importer, PackageGoVersion(ws, pkg.Dir), errs.add)
	info := &gotypes.Info{
		Types:        make(map[ast.Expr]gotypes.TypeAndValue),
		Defs:         make(map[*ast.Ident]gotypes.Object),
		Uses:         make(map[*ast.Ident]gotypes.Object),
		Implicits:    make(map[ast.Node]gotypes.Object),
		Scopes:       make(map[ast.Node]*gotypes.Scope),
		Selections:   make(map[*ast.SelectorExpr]*gotypes.Selection),
		Instances:    make(map[*ast.Ident]gotypes.Instance),
		FileVersions: make(map[*ast.File]string),
	}
	typesPkg, err := conf.Check(pkg.ImportPath, ws.FileSet, files, info)

	return typesPkg, info, err
}

// workspaceImporter implements go/types.Importer using workspace-local packages
// with fallback to source-based importing for stdlib/external packages.
type workspaceImporter struct {
	ws     *types.Workspace
	fset   *token.FileSet
	parser *GoParser
	std    gotypes.Importer

	// extOnce guards the first listing of external (non-workspace-local)
	// packages via go/packages, run by the first Import call that misses
	// ws.ImportToPath.
	extOnce sync.Once
	// ext holds the listed packages; nil when nothing was listed. Set by
	// extOnce, added to by RefreshExternals.
	ext *externalSet
	// listedFor holds the external import paths listed so far, or asked for in vain.
	listedFor map[string]bool
	// extErr records why the load produced no (or a partial) result, purely
	// for the Debug log below — a failure here is not fatal, it just means
	// the importer.Default() fallback is all that's left.
	extErr error

	// fallback is the primary view's importer; its external packages stand in
	// when this view's own load fails. Nil on the primary.
	fallback *workspaceImporter
	// fellBack is set, under parser.mu, once ext was taken from fallback.
	fellBack bool

	// productionOnly memoizes the production-files-only (no _test.go at all)
	// check of a workspace-local package, computed on demand by Import when
	// that package's own real check (production + in-package tests, owned by
	// typeCheckLocked) is already in progress further up this call stack —
	// see the comment at that call site for why. Guarded by checkMu like
	// typeCheckInProgress: only the single goroutine holding a type-check
	// session ever touches it.
	productionOnly map[*types.Package]*gotypes.Package

	// prodCycles caches the production import cycles of ws; nil when it has
	// to be rebuilt. Atomic because InvalidateTypeCheck clears it without
	// holding checkMu.
	prodCycles atomic.Pointer[prodCycles]
}

// loadExternal populates imp.ext with the packages the workspace's files
// import from outside it. This is what lets third-party modules resolve:
// importer.Default() cannot see the module cache. Guarded by extOnce. It can
// take seconds and must not be called with parser.mu held.
func (imp *workspaceImporter) loadExternal() {
	paths := imp.externalImports()
	imp.listedFor = paths

	// Without a go.mod (or root) go/packages has nothing to resolve against.
	if imp.ws.Module == nil || imp.ws.RootPath == "" || len(paths) == 0 {
		return
	}

	roots, err := imp.listExternal(paths)
	if err != nil {
		imp.parser.logger.Debug("external package load failed", "config", imp.parser.buildConfig.Key(), "err", err)
		imp.failExternal(err)

		return
	}

	imp.ext = newExternalSet(imp.parser.sources, imp.parser.buildConfig.GOARCH)
	imp.addExternal(roots)
}

// addExternal records listed packages. Copies of workspace packages, which
// external ones may import, are left out: they would stand in for ones removed later.
func (imp *workspaceImporter) addExternal(roots []*packages.Package) {
	imp.ext.addAll(roots)

	for path := range imp.ws.ImportToPath {
		delete(imp.ext.byPath, path)
	}
}

// listExternal lists the packages at paths, with all they import, through
// go/packages, each as the module that imports it resolves it.
func (imp *workspaceImporter) listExternal(paths map[string]bool) ([]*packages.Package, error) {
	if imp.ws.Modules == nil {
		return imp.listIn(imp.ws.RootPath, paths)
	}

	byModule := make(map[string]map[string]bool)

	for _, pkg := range imp.ws.Packages {
		dir, _ := moduleAround(imp.ws.Modules, pkg.Dir)

		for _, path := range importsOf(pkg) {
			if !paths[path] {
				continue
			}

			if byModule[dir] == nil {
				byModule[dir] = make(map[string]bool)
			}

			byModule[dir][path] = true
		}
	}

	var roots []*packages.Package

	for _, dir := range slices.Sorted(maps.Keys(byModule)) {
		listed, err := imp.listIn(dir, byModule[dir])
		if err != nil {
			return nil, fmt.Errorf("module %s: %w", dir, err)
		}

		roots = append(roots, listed...)
	}

	return roots, nil
}

// listIn lists the packages at paths as go/packages sees them from dir.
func (imp *workspaceImporter) listIn(dir string, paths map[string]bool) ([]*packages.Package, error) {
	var patterns []string

	for _, path := range slices.Sorted(maps.Keys(paths)) {
		// Files with syntax errors can hold anything for a path.
		if path != "C" && module.CheckImportPath(path) == nil {
			patterns = append(patterns, path)
		}
	}

	if len(patterns) == 0 {
		return nil, nil // no patterns would mean the current directory
	}

	cfg := imp.parser.buildConfig

	env, flags := externalLoadSettings(cfg, runtime.GOOS, runtime.GOARCH)
	if outsideGoWork(dir) {
		env = append(env, "GOWORK=off")
	}

	// No NeedTypes: externalSet types only what is imported, when it is.
	mode := packages.NeedName | packages.NeedImports | packages.NeedDeps

	switch {
	case imp.parser.partial:
		// Navigation goes to the files themselves, needs the columns export
		// data lacks, and has no use for what cgo generates.
		mode |= packages.NeedFiles
	case cfg.isPort(runtime.GOOS, runtime.GOARCH):
		mode |= packages.NeedCompiledGoFiles | packages.NeedExportFile
	default:
		// Export data of another port would have to be compiled first.
		mode |= packages.NeedCompiledGoFiles
	}

	roots, err := imp.parser.loadPackages(&packages.Config{
		Mode: mode,
		Dir:  dir,
		Fset: imp.fset,
		// externalLoadSettings keeps a cold module cache from turning a request
		// into a download: GOPROXY=off alone lets GOPRIVATE modules past.
		Env:        append(os.Environ(), env...),
		BuildFlags: flags,
		Overlay:    imp.parser.sources.overlay,
	}, patterns...)
	if err != nil {
		return nil, fmt.Errorf("list external packages: %w", err)
	}

	return roots, nil
}

func (imp *workspaceImporter) interfaceMethods(paths []string) map[string]bool {
	imp.extOnce.Do(imp.loadExternal)

	if imp.ext == nil {
		return nil
	}

	return imp.ext.interfaceMethods(paths)
}

// warm loads the external packages and type-checks those a workspace file
// imports, which are the ones a type-check of the workspace asks for.
func (imp *workspaceImporter) warm() {
	imp.extOnce.Do(imp.loadExternal)

	if imp.ext == nil {
		return
	}

	for _, pkg := range imp.ws.Packages {
		for _, group := range []map[string]*types.File{pkg.Files, pkg.TestFiles} {
			for _, file := range group {
				imp.warmImports(file)
			}
		}
	}
}

func (imp *workspaceImporter) warmImports(file *types.File) {
	if file.AST == nil {
		return
	}

	for _, spec := range file.AST.Imports {
		path := strings.Trim(spec.Path.Value, `"`)

		_, local := imp.ws.ImportToPath[path]
		if !local {
			_, _ = imp.ext.lookup(path)
		}
	}
}

// externalLoadSettings returns the environment additions and build flags that
// make packages.Load resolve third-party modules under cfg. Cgo stays off for
// any port but the host's, which would need a C cross toolchain, unless the
// port must link externally: without cgo go list resolves no imports of its
// main packages, while a missing toolchain only fails the cgo packages.
func externalLoadSettings(cfg BuildConfig, hostOS, hostArch string) (env, flags []string) {
	cgo := "0"
	if cfg.Cgo && cfg.isPort(hostOS, hostArch) || mustLinkExternal(cfg.GOOS, cfg.GOARCH) {
		cgo = "1"
	}

	env = []string{"GOPROXY=off", "GONOPROXY=none", "GOOS=" + cfg.GOOS, "GOARCH=" + cfg.GOARCH, "CGO_ENABLED=" + cgo}

	tags := normalizeTags(cfg.Tags)
	if len(tags) > 0 {
		flags = []string{"-tags=" + strings.Join(tags, ",")}
	}

	return env, flags
}

// mustLinkExternal mirrors the cgo-less half of Go's internal/platform.MustLinkExternal.
func mustLinkExternal(goos, goarch string) bool {
	return goos == "ios" || goos == "android" && goarch != "arm64"
}

// failExternal records a failed load and, on a secondary view, adopts the
// primary view's external packages in its place.
func (imp *workspaceImporter) failExternal(err error) {
	if imp.fallback != nil {
		imp.fallback.extOnce.Do(imp.fallback.loadExternal)
		imp.ext = imp.fallback.ext
	}

	imp.parser.mu.Lock()
	defer imp.parser.mu.Unlock()

	imp.extErr = err
	imp.fellBack = imp.fallback != nil
}

// externalFallback reports whether the external packages were taken from
// another view, and the load error that caused it.
func (p *GoParser) externalFallback() (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.importer == nil || !p.importer.fellBack {
		return false, nil
	}

	return true, p.importer.extErr
}

// externalImports returns the import paths the workspace's files name that are
// not workspace-local, stdlib ones included.
//
// It reads import paths straight from the parsed ASTs rather than from
// pkg.Imports, because ParsePackage only accumulates pkg.Imports from non-test
// files. A package whose only third-party dependency appears in a _test.go
// would otherwise look dependency-free, and since TypeCheckPackage folds
// in-package test files into the same check, that would silently cost those
// test files their type information.
func (imp *workspaceImporter) externalImports() map[string]bool {
	paths := make(map[string]bool)

	for _, pkg := range imp.ws.Packages {
		for _, path := range importsOf(pkg) {
			_, local := imp.ws.ImportToPath[path]
			if !local {
				paths[path] = true
			}
		}
	}

	return paths
}

// importsOf returns the import paths the files of pkg name, test files included.
func importsOf(pkg *types.Package) []string {
	var paths []string

	for _, group := range []map[string]*types.File{pkg.Files, pkg.TestFiles} {
		for _, file := range group {
			for _, spec := range file.AST.Imports {
				paths = append(paths, strings.Trim(spec.Path.Value, `"`))
			}
		}
	}

	return paths
}

// unlisted returns the external paths the workspace imports that were neither
// listed nor asked for. There are none before the first listing.
func (imp *workspaceImporter) unlisted() map[string]bool {
	if imp.listedFor == nil {
		return nil
	}

	paths := imp.externalImports()
	maps.DeleteFunc(paths, func(path string, _ bool) bool { return imp.listedFor[path] || imp.ext.lists(path) })

	return paths
}

// RefreshExternals lists the external packages that the files of ws have come
// to import since the last listing. The packages listed before and the
// type-checks that hold their types stay.
func (p *GoParser) RefreshExternals(ws *types.Workspace) {
	imp := p.importer

	paths := imp.unlisted()
	if len(paths) == 0 {
		return
	}

	fellBack, _ := p.externalFallback()
	if imp.ext == nil || fellBack {
		p.resetExternals(ws)
		return
	}

	p.checkMu.Lock()
	defer p.checkMu.Unlock()

	maps.Copy(imp.listedFor, paths)

	roots, err := imp.listExternal(paths)
	if err != nil {
		p.logger.Warn("listing newly imported packages failed", "config", p.buildConfig.Key(), "err", err)
		return
	}

	imp.addExternal(roots)
}

// resetExternals makes the next type-check list the external packages again,
// and drops every type-check, which may hold types from elsewhere.
func (p *GoParser) resetExternals(ws *types.Workspace) {
	p.checkMu.Lock()
	p.importer.extOnce = sync.Once{}
	p.importer.ext = nil
	p.importer.listedFor = nil
	p.checkMu.Unlock()

	p.mu.Lock()
	p.importer.extErr = nil
	p.importer.fellBack = false
	p.mu.Unlock()

	p.releaseTypeChecks(ws)
}

func (imp *workspaceImporter) Import(path string) (*gotypes.Package, error) {
	// Check if this is a workspace-local package
	fsPath, ok := imp.ws.ImportToPath[path]
	if ok {
		pkg, ok := imp.ws.Packages[fsPath]
		if ok {
			err := imp.productionCycleError(pkg)
			if err != nil {
				return nil, err
			}
			// Import is only ever reached from inside go/types.Config.Check,
			// which runs under a type-check session, so p.checkMu is already
			// held by this goroutine and typeCheckInProgress belongs to this
			// call stack alone.
			if imp.parser.typeCheckInProgress[pkg] {
				// pkg's own real check — production files folded together
				// with its in-package _test.go files, owned by
				// typeCheckLocked — is already running further up this call
				// stack. That combined graph can have cycles that would not
				// exist in production code alone: "A_test.go imports B, B's
				// own test files (folded into B's check the same way) import
				// back to A" is reachable despite Go forbidding import
				// cycles outside tests. Recursing into typeCheckLocked here
				// would not terminate.
				//
				// Go itself resolves exactly this by never letting anything
				// import a package's test-augmented compiled form: only that
				// package's own test binary ever sees it, and every other
				// importer — including another package's test files — links
				// against the plain, non-test-augmented package. Mirror that
				// here: hand back pkg's production-files-only view instead of
				// an empty placeholder. A package with no symbols at all
				// would make every reference into pkg from the caller
				// "undefined", in its production files as much as its tests.
				//
				// This rescue view is deliberately never written to
				// pkg.TypesPkg/TypesInfo/TypesChecked: those remain owned
				// exclusively by pkg's real, combined check, which still runs
				// (once, normally, non-reentrantly) whenever the traversal
				// reaches pkg directly rather than through this in-progress
				// path — and that real check is what every OTHER, non-cyclic
				// importer of pkg continues to see. Only a caller that hits
				// pkg while it is genuinely on the stack gets this narrower,
				// tests-excluded substitute, exactly mirroring the narrower
				// (production-only) view Go itself hands to such a caller.
				return imp.productionOnlyPackage(pkg)
			}

			// Type-check this dependency first (lazy/recursive). Call the
			// locked variant: re-entering TypeCheckPackage would try to take
			// checkMu a second time on this goroutine and deadlock.
			imp.parser.typeCheckLocked(imp.ws, pkg)

			// If, DURING that call, pkg was itself reached reentrantly —
			// its own combined check was still on this very call stack when
			// some OTHER import needed it, triggering the production-only
			// rescue in the in-progress branch above — then pkg.TypesPkg
			// (the real, combined check that just finished) and that rescue
			// value are two INDEPENDENTLY type-checked *types.Package
			// instances for the very same declarations: structurally
			// identical but nominally distinct types to go/types, since
			// Check() never reuses an Object across two separate
			// invocations. Handing out pkg.TypesPkg here, to this caller,
			// while some OTHER caller (reached earlier, nested inside this
			// very check) already received the rescue view, would let both
			// views collide the moment anything downstream tries to use a
			// value that crossed both: one package's own field (typed via
			// the rescue view of a dependency) fails to type-check as an
			// argument to a DIFFERENT package's function (typed via that
			// same dependency's real, combined view), with a spurious
			// "cannot use ... as ... value" error.
			//
			// Once pkg has been rescued anywhere in this importer's
			// lifetime, keep returning that SAME rescue value to every
			// caller from here on, including this one, so nothing
			// downstream ever sees both. pkg.TypesInfo (used for pkg's OWN
			// reference index — finding call sites inside pkg's own test
			// files) is unaffected: this only changes what OTHER packages
			// see when THEY import pkg.
			rescued, ok := imp.productionOnly[pkg]
			if ok {
				return rescued, nil
			}

			imp.parser.mu.Lock()
			typesPkg := pkg.TypesPkg
			imp.parser.mu.Unlock()

			// Whenever a check attempt has completed — success or failure —
			// use whatever it produced. go/types.Config.Check returns a
			// populated package even on error, so re-checking a failed
			// package would not improve on this and would re-trigger the
			// same cascade of dependency re-checks the memoisation exists to
			// prevent. typesPkg is nil here only for a package of test files
			// whose every test file was excluded, in which case there is
			// nothing useful to hand back and the stdlib fallback below is
			// the last resort.
			if typesPkg != nil {
				return typesPkg, nil
			}
		}
	}

	// Not a workspace-local package. Load (once) and consult the set of
	// externally-resolved packages before falling back to importer.Default(),
	// which is GOPATH-based and cannot see anything in the module cache — on
	// a real workspace that fails on essentially every third-party import.
	imp.extOnce.Do(imp.loadExternal)

	pkg, err := imp.ext.lookup(path)
	if !errors.Is(err, errNotListed) {
		return pkg, err
	}

	// Last resort: stdlib/export data via the GOPATH-based importer. Reached
	// when the go/packages load failed entirely, found nothing for this path
	// (e.g. a deliberately-unresolvable import in a synthetic test
	// workspace), or the workspace had no go.mod to load against.
	if imp.std == nil {
		imp.std = importer.Default()
	}

	return imp.std.Import(path)
}

// productionOnlyPackage returns pkg's production-files-only *types.Package —
// no _test.go files at all, in-package or external — computing and
// memoizing it on first use. Called only from Import's in-progress branch
// above; see that comment for why this exists and what it deliberately does
// NOT touch (pkg.TypesPkg/TypesInfo/TypesChecked).
//
// This check can recurse into Import for what pkg's production files import.
// It terminates because Import rejects a production import cycle, a package
// importing itself included (see productionCycleError), before recursing, so
// the walk never re-enters a package still being resolved on the stack.
func (imp *workspaceImporter) productionOnlyPackage(pkg *types.Package) (*gotypes.Package, error) {
	cached, ok := imp.productionOnly[pkg]
	if ok {
		return cached, nil
	}

	files := productionASTs(pkg)
	if len(files) == 0 {
		// A package of test files only: its production view is empty.
		return gotypes.NewPackage(pkg.ImportPath, pkg.Name), nil
	}

	// checkFiles routes back through imp (the same workspaceImporter) for
	// whatever these files import, so a second in-progress package reached
	// from here takes this same rescue path recursively. go/types.Config.Check
	// returns a non-nil, Complete() package even when checking fails (partial
	// results from whatever it managed to resolve) — see typeCheckLocked's
	// own comment on the same guarantee — so the result is usable regardless
	// of whether err is nil.
	typesPkg, _, _ := imp.parser.checkFiles(imp.ws, pkg, files, &typeErrors{})

	if imp.productionOnly == nil {
		imp.productionOnly = make(map[*types.Package]*gotypes.Package)
	}

	imp.productionOnly[pkg] = typesPkg

	return typesPkg, nil
}

// prodCycles holds the workspace's production import graph and the SCC of
// each package; an edge lies on a cycle exactly when both ends share an SCC.
type prodCycles struct {
	graph map[string][]string
	scc   map[string]int
}

func newProdCycles(ws *types.Workspace) *prodCycles {
	g := ImportGraph(ws).Production
	c := &prodCycles{graph: g, scc: make(map[string]int, len(g))}
	index := make(map[string]int, len(g))
	low := make(map[string]int, len(g))
	onStack := make(map[string]bool, len(g))
	var stack []string
	next, comp := 0, 0
	var connect func(v string)

	connect = func(v string) {
		index[v], low[v] = next, next
		next++

		stack = append(stack, v)

		onStack[v] = true
		for _, w := range g[v] {
			_, seen := index[w]
			if !seen {
				connect(w)

				if low[w] < low[v] {
					low[v] = low[w]
				}
			} else if onStack[w] {
				if index[w] < low[v] {
					low[v] = index[w]
				}
			}
		}

		if low[v] != index[v] {
			return
		}

		for {
			w := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[w] = false

			c.scc[w] = comp
			if w == v {
				break
			}
		}

		comp++
	}
	for _, v := range slices.Sorted(maps.Keys(g)) {
		_, seen := index[v]
		if !seen {
			connect(v)
		}
	}

	return c
}

// onCycle reports whether the production edge from -> to lies on a cycle.
func (c *prodCycles) onCycle(from, to string) bool {
	if !slices.Contains(c.graph[from], to) {
		return false
	}

	a, aok := c.scc[from]
	b, bok := c.scc[to]

	return aok && bok && a == b
}

// path returns the shortest production path from -> ... -> to, or nil.
func (c *prodCycles) path(from, to string) []string {
	prev := map[string]string{from: ""}

	queue := []string{from}
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]

		for _, w := range c.graph[v] {
			_, seen := prev[w]
			if seen {
				continue
			}

			prev[w] = v
			if w == to {
				var out []string
				for x := to; x != ""; x = prev[x] {
					out = append([]string{x}, out...)
				}

				return out
			}

			queue = append(queue, w)
		}
	}

	return nil
}

// productionCycleError returns an import-cycle error when the package being
// checked (top of checkStack) imports pkg from production code and pkg reaches
// it back through production code, or is pkg and imports itself from production
// code. Edges through test files never qualify.
func (imp *workspaceImporter) productionCycleError(pkg *types.Package) error {
	stack := imp.parser.checkStack
	if len(stack) == 0 {
		return nil
	}

	importer := stack[len(stack)-1]
	if importer == pkg && importsItself(pkg) {
		return fmt.Errorf("import cycle not allowed: %s -> %s", pkg.ImportPath, pkg.ImportPath)
	}

	c := imp.prodCycles.Load()
	if c == nil {
		c = newProdCycles(imp.ws)
		imp.prodCycles.Store(c)
	}

	if !c.onCycle(importer.Path, pkg.Path) {
		return nil
	}

	names := []string{importer.ImportPath}
	for _, fs := range c.path(pkg.Path, importer.Path) {
		names = append(names, imp.importPathOf(fs))
	}

	return fmt.Errorf("import cycle not allowed: %s", strings.Join(names, " -> "))
}

// importsItself reports whether a production file of pkg imports pkg.
func importsItself(pkg *types.Package) bool {
	for _, f := range productionASTs(pkg) {
		for _, spec := range f.Imports {
			if strings.Trim(spec.Path.Value, "\"`") == pkg.ImportPath {
				return true
			}
		}
	}

	return false
}

func (imp *workspaceImporter) importPathOf(fsPath string) string {
	p, ok := imp.ws.Packages[fsPath]
	if ok {
		return p.ImportPath
	}

	return fsPath
}
