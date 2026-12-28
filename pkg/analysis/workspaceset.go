package analysis

import (
	"errors"
	"fmt"
	"go/token"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/mamaar/gorefactor/pkg/types"
)

// View is one build configuration's projection of a workspace set's sources.
type View struct {
	Config    BuildConfig
	Workspace *types.Workspace
	Parser    *GoParser
	Resolver  *SymbolResolver
	Analyzer  *DependencyAnalyzer

	refMu    sync.RWMutex
	refIndex *ReferenceIndex

	derivedMu sync.Mutex
	derived   map[string]any
}

// ReferenceIndex returns the view's reference index, building and caching it
// on first use.
func (v *View) ReferenceIndex() (*ReferenceIndex, error) {
	v.refMu.RLock()
	idx := v.refIndex
	v.refMu.RUnlock()

	if idx != nil {
		return idx, nil
	}

	v.refMu.Lock()
	defer v.refMu.Unlock()

	if v.refIndex == nil {
		idx := v.Resolver.BuildLazyReferenceIndex()
		if idx == nil {
			return nil, fmt.Errorf("failed to build reference index")
		}

		v.refIndex = idx
	}

	return v.refIndex, nil
}

// InvalidateReferenceIndex drops the cached reference index.
func (v *View) InvalidateReferenceIndex() {
	v.refMu.Lock()
	defer v.refMu.Unlock()

	v.refIndex = nil
}

// Derived returns what build returned for key since the sources of the view last
// changed, calling it on first use. Concurrent callers wait for one build, so
// build must not call Derived. An error is not kept.
func (v *View) Derived(key string, build func() (any, error)) (any, error) {
	v.derivedMu.Lock()
	defer v.derivedMu.Unlock()

	d, ok := v.derived[key]
	if ok {
		return d, nil
	}

	d, err := build()
	if err != nil {
		return nil, err
	}

	if v.derived == nil {
		v.derived = make(map[string]any)
	}

	v.derived[key] = d

	return d, nil
}

// InvalidateDerived drops what Derived keeps. Call it when a source changes.
func (v *View) InvalidateDerived() {
	v.derivedMu.Lock()
	defer v.derivedMu.Unlock()

	v.derived = nil
}

// Sources returns every file of the view's source tree, those its
// configuration leaves out included.
func (v *View) Sources() *SourceTree { return v.Parser.sources }

// WarmExternals loads the view's third-party packages and type-checks those
// its files import, without type-checking any workspace package.
func (v *View) WarmExternals() { v.Parser.importer.warm() }

// DropTypeInfo frees the type information of every package and the cached
// reference index, and keeps what the checks recorded about test files, so
// UncheckedFiles answers as before. The packages are not type-checked again
// until ReleaseTypeInfo.
func (v *View) DropTypeInfo() {
	v.Parser.dropTypeInfo(v.Workspace)
	v.InvalidateReferenceIndex()
}

// ReleaseTypeInfo drops the type-check results of every package and the cached
// reference index. The packages are type-checked again on next use; the
// third-party packages stay loaded.
func (v *View) ReleaseTypeInfo() {
	v.Parser.releaseTypeChecks(v.Workspace)
	v.InvalidateReferenceIndex()
}

// Approximate reports whether the view type-checks against the primary view's
// third-party packages because loading them under its own configuration
// failed, and that failure. It is known once a type-check has needed them.
func (v *View) Approximate() (bool, error) { return v.Parser.externalFallback() }

// ApproximateView is a built view whose third-party packages came from the
// primary view, and why.
type ApproximateView struct {
	Config BuildConfig
	Err    error
}

// WorkspaceSet holds one source tree and a view of it per build configuration.
// The primary view is built at load, the others on first request.
type WorkspaceSet struct {
	root   string
	module *types.Module
	// moduleFiles is what readModuleFiles returned at load.
	moduleFiles map[string]string
	logger      *slog.Logger
	tree        *SourceTree
	primary     *View

	// partial is set for a navigation set; see GoParser.partial.
	partial bool
	// modules is set for a set of several modules; see types.Workspace.Modules.
	modules map[string]string
	first   *types.Module // the Module of such a set

	// mu guards views and covering. It is taken after the caller's workspace
	// lock (MCPServer.mu) and before any View, GoParser or SourceTree lock;
	// type-checking never takes it.
	mu       sync.Mutex
	views    map[string]*View // by BuildConfig.Key
	covering *Covering
}

// LoadWorkspaceSet reads and parses every .go file under root once and builds
// the primary view.
func LoadWorkspaceSet(root string, primary BuildConfig, logger *slog.Logger) (*WorkspaceSet, error) {
	return LoadOverlaidWorkspaceSet(root, primary, nil, logger)
}

// LoadOverlaidWorkspaceSet is LoadWorkspaceSet reading files through overlay;
// SyncSource takes in a change to it.
func LoadOverlaidWorkspaceSet(root string, primary BuildConfig, overlay Overlay, logger *slog.Logger) (*WorkspaceSet, error) {
	tree := NewSourceTree(token.NewFileSet())
	tree.overlay = overlay

	return (&WorkspaceSet{tree: tree}).load(root, primary, tree.Load, logger)
}

// LoadModulesSet is LoadOverlaidWorkspaceSet for the modules at dirs, absolute
// paths, of which the first is the workspace's Module. Modules nested below one
// of dirs are left out unless they are among them.
func LoadModulesSet(dirs []string, primary BuildConfig, overlay Overlay, logger *slog.Logger) (*WorkspaceSet, error) {
	tree := NewSourceTree(token.NewFileSet())
	tree.overlay = overlay

	modules := make(map[string]string, len(dirs))
	root := dirs[0]

	for _, dir := range dirs {
		module := readModule(dir)
		if module != nil {
			modules[dir] = module.Path
		} else {
			modules[dir] = ""
		}

		for !within(root, dir) {
			root = filepath.Dir(root)
		}
	}

	load := func(string) error {
		for _, dir := range dirs {
			err := tree.loadOwn(dir)
			if err != nil {
				return fmt.Errorf("module %s: %w", dir, err)
			}
		}

		return nil
	}

	first := readModule(dirs[0])
	if first == nil {
		first = &types.Module{}
	}

	set := &WorkspaceSet{tree: tree, modules: modules, first: first}

	return set.load(root, primary, load, logger)
}

// within reports whether path is dir or lies below it.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

// LoadNavigationSet is LoadWorkspaceSet for looking code up, not for changing
// it: files with syntax errors and test files with type errors stay in, with
// what could be resolved in them, and modules nested below root are left out.
// Files are read through overlay; SyncSource takes in a change to it.
func LoadNavigationSet(root string, primary BuildConfig, overlay Overlay, logger *slog.Logger) (*WorkspaceSet, error) {
	tree := NewSourceTree(token.NewFileSet())
	tree.overlay = overlay
	tree.repair = true

	return (&WorkspaceSet{tree: tree, partial: true}).load(root, primary, tree.LoadModule, logger)
}

// load fills in s from the files loadTree records for root.
func (s *WorkspaceSet) load(root string, primary BuildConfig, loadTree func(string) error, logger *slog.Logger) (*WorkspaceSet, error) {
	absRoot, err := absWorkspaceRoot(root)
	if err != nil {
		logger.Error("failed to get absolute path", "path", root, "err", err)
		return nil, err
	}

	logger.Info("parsing workspace", "path", absRoot)

	err = loadSources(loadTree, absRoot)
	if err != nil {
		logger.Error("workspace discovery failed", "path", root, "err", err)
		return nil, err
	}

	s.root = absRoot
	s.module = readModule(absRoot)

	if s.modules != nil {
		s.module = s.first
	}

	s.moduleFiles = readModuleFiles(absRoot)
	s.logger = logger
	s.views = make(map[string]*View)

	s.primary = s.buildView(primary)

	s.views[primary.Key()] = s.primary

	return s, nil
}

// buildView projects the source tree under cfg and indexes the result. It
// reads and parses nothing.
func (s *WorkspaceSet) buildView(cfg BuildConfig) *View {
	parser := newViewParser(s.logger, s.tree, cfg)
	parser.partial = s.partial
	parser.modules = s.modules

	ws := parser.projectWorkspace(s.root, s.module)
	if s.primary != nil {
		parser.importer.fallback = s.primary.Parser.importer
	}

	resolver := NewSymbolResolver(ws, s.logger)

	resolver.inspectors = s.tree.inspectors
	for _, pkg := range ws.Packages {
		_ = resolver.BuildSymbolTable(pkg)
	}

	analyzer := NewDependencyAnalyzer(ws, s.logger)
	_ = analyzer.BuildDependencyGraph()

	return &View{Config: cfg, Workspace: ws, Parser: parser, Resolver: resolver, Analyzer: analyzer}
}

// Lenient returns a view of the same files and configuration that keeps the test
// files with type errors, to plan what stays within one file.
func (v *View) Lenient() *View {
	parser := newViewParser(v.Parser.logger, v.Parser.sources, v.Config)
	parser.partial = true
	parser.modules = v.Parser.modules

	ws := parser.projectWorkspace(v.Workspace.RootPath, v.Workspace.Module)
	parser.importer.fallback = v.Parser.importer

	return &View{Config: v.Config, Workspace: ws, Parser: parser}
}

// Primary returns the view of the configuration the set was loaded under.
func (s *WorkspaceSet) Primary() *View { return s.primary }

// Sources returns the config-independent record of every loaded file.
func (s *WorkspaceSet) Sources() *SourceTree { return s.tree }

// Covering returns the build configurations that together include every
// recorded file, computing them on first use after the source tree changed.
func (s *WorkspaceSet) Covering() Covering {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.coveringLocked()
}

func (s *WorkspaceSet) coveringLocked() Covering {
	if s.covering == nil {
		c := ComputeCovering(s.tree, s.primary.Config)
		s.covering = &c
	}

	return *s.covering
}

// Views returns one view per configuration of the covering, primary first,
// building those not built yet.
func (s *WorkspaceSet) Views() ([]*View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	configs := s.coveringLocked().Configs
	s.pruneLocked(configs)

	views := make([]*View, 0, len(configs))
	for _, cfg := range configs {
		v := s.viewLocked(cfg)

		views = append(views, v)
	}

	return views, nil
}

func (s *WorkspaceSet) viewLocked(cfg BuildConfig) *View {
	key := cfg.Key()

	v := s.views[key]
	if v != nil {
		return v
	}

	v = s.buildView(cfg)

	s.views[key] = v

	return v
}

// pruneLocked drops the built views whose configuration is not in configs.
func (s *WorkspaceSet) pruneLocked(configs []BuildConfig) {
	keep := make(map[string]bool, len(configs))
	for _, cfg := range configs {
		keep[cfg.Key()] = true
	}

	for key := range s.views {
		if !keep[key] {
			delete(s.views, key)
		}
	}
}

// ApproximateViews lists the built views that are approximate. A view is known
// to be approximate only once a type-check has needed its third-party packages.
func (s *WorkspaceSet) ApproximateViews() []ApproximateView {
	var out []ApproximateView

	for _, v := range s.BuiltViews() {
		approx, err := v.Approximate()
		if approx {
			out = append(out, ApproximateView{Config: v.Config, Err: err})
		}
	}

	return out
}

// BuiltViews returns the views built so far that the covering still holds,
// primary first, and drops the rest.
func (s *WorkspaceSet) BuiltViews() []*View {
	s.mu.Lock()
	defer s.mu.Unlock()

	views := []*View{s.primary}
	if len(s.views) == 1 {
		return views
	}

	configs := s.coveringLocked().Configs
	s.pruneLocked(configs)

	for _, cfg := range configs[1:] {
		v := s.views[cfg.Key()]
		if v != nil {
			views = append(views, v)
		}
	}

	return views
}

// ViewOf returns the built view that owns ws, or nil.
func (s *WorkspaceSet) ViewOf(ws *types.Workspace) *View {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, v := range s.views {
		if v.Workspace == ws {
			return v
		}
	}

	return nil
}

// ErrSkippedSource reports that SyncSource does not track the path: it is not a
// .go file or lies in a skipped directory.
var ErrSkippedSource = errors.New("source file is not tracked")

// ErrSourceRemoved reports that SyncSource found the path missing on disk and
// forgot it.
var ErrSourceRemoved = errors.New("source file was removed")

// SyncSource brings the shared source tree in line with path on disk or in the
// overlay: a missing file is forgotten (ErrSourceRemoved), a recorded one is
// re-read, a new one is recorded. Untracked paths yield ErrSkippedSource. Views are not touched;
// ProjectFile applies the result to each.
func (s *WorkspaceSet) SyncSource(path string) (*SourceFile, error) {
	if !strings.HasSuffix(path, ".go") {
		return nil, ErrSkippedSource
	}

	defer s.invalidateCovering()

	path = absDir(path)
	root := s.root

	if s.modules != nil {
		root, _ = moduleAround(s.modules, filepath.Dir(path))
	}

	if InSkippedDir(root, filepath.Dir(path)) {
		return nil, ErrSkippedSource
	}

	_, overlaid := s.tree.overlay[path]

	_, err := os.Stat(path)
	if err != nil && !overlaid {
		// ENOTDIR: a directory of the path has become a file.
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return nil, err
		}

		s.tree.Remove(path)

		return nil, ErrSourceRemoved
	}

	dir := filepath.Dir(path)
	if !s.tree.loaded(dir) {
		err := s.tree.AddDir(dir)
		if err != nil {
			return nil, err
		}

		return s.tree.File(path), nil
	}

	if s.tree.File(path) != nil {
		return s.tree.Replace(path)
	}

	return s.tree.Add(path)
}

// DependsOn reports whether a built view resolved an import to the package in
// dir, which is outside the workspace, or asked for it by importPath. SyncSource
// does not follow changes to such a package: see SyncDependencies.
func (s *WorkspaceSet) DependsOn(dir, importPath string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, v := range s.views {
		ext := v.Parser.importer.ext
		if ext.lists(importPath) || ext.hasDir(dir) {
			return true
		}
	}

	return false
}

// HoldsListingError reports whether a built view asked for the package at dir,
// a directory of the set without one, and keeps why it could not be read. The
// set does not follow changes to that: load it again.
func (s *WorkspaceSet) HoldsListingError(dir string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, v := range s.views {
		if v.Parser.importer.ext.unread(computeImportPath(v.Workspace, dir)) {
			return true
		}
	}

	return false
}

func (s *WorkspaceSet) invalidateCovering() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.covering = nil
}

// InvalidateReferenceIndexes drops the cached reference index of every built view.
func (s *WorkspaceSet) InvalidateReferenceIndexes() {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, v := range s.views {
		v.InvalidateReferenceIndex()
	}
}
