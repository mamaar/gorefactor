// Package navigation answers where a Go identifier is declared and where it is
// used, given its place in a file. It only reads: code that does not compile
// is searched as far as it can be understood.
package navigation

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/fsnotify/fsnotify"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/watch"
)

// ErrNoIdentifier reports a position that names nothing.
var ErrNoIdentifier = errors.New("no identifier here")

// Location is a range of bytes in a file.
type Location struct {
	Path   string
	Offset int
	End    int
}

// References is where an object is declared and where it is used. Only a
// package has more than one declaration: its clauses. Uses of a
// method include those of the methods it stands for through an interface, for an
// interface no module declares only in the method's own package.
type References struct {
	Declarations []Location
	Uses         []Location // by path and offset, only in the workspace
}

// Navigator looks up identifiers in the modules at and below its folders. It
// is safe for concurrent use.
type Navigator struct {
	// Loading, if set before first use, is called before modules are loaded
	// again, and what it returns once they are.
	Loading func() (done func())

	logger *slog.Logger

	// mu guards what follows. Snapshots hold it for reading, what changes the
	// text or the modules for writing.
	mu      sync.RWMutex
	folders []string
	stale   bool      // modules must be loaded again before they are used
	modules []*module // a nested module before the one around it

	open   analysis.Overlay // unsaved text of files
	edited []string         // files whose text in open the modules lack

	// depMu is held by a lookup from a file outside the workspace: only one such
	// package has its function bodies checked at a time.
	depMu sync.Mutex

	gorootMu sync.Mutex
	goroot   string // set on first use, as is modcache
	modcache string
	// goprivate is nil until asked for.
	goprivate *string

	packages analysis.PackageIndex
}

type module struct {
	dir     string
	set     *analysis.WorkspaceSet
	updater *watch.WorkspaceUpdater
}

// New returns a navigator of the modules at and below folders, absolute paths,
// or of the module around one when there are none in it. They are loaded by the
// first lookup, and by the next one if that fails.
func New(logger *slog.Logger, folders ...string) *Navigator {
	n := &Navigator{logger: logger, open: make(analysis.Overlay)}
	n.SetFolders(folders...)

	return n
}

// SetFolders replaces the folders whose modules are searched.
func (n *Navigator) SetFolders(folders ...string) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.folders = nil
	for _, f := range folders {
		n.folders = append(n.folders, filepath.Clean(f))
	}

	n.stale = true
}

// Edit makes content, which may not be saved, the text of the .go file at path
// until Close. The next lookup takes it in.
func (n *Navigator) Edit(path string, content []byte) {
	if !strings.HasSuffix(path, ".go") {
		return
	}

	n.mu.Lock()
	defer n.mu.Unlock()

	before, err := n.open.ReadFile(path)
	n.open[path] = content

	if err != nil || !bytes.Equal(before, content) {
		n.edited = append(n.edited, path)
	}
}

// Close makes the text of the file at path what is on disk again.
func (n *Navigator) Close(path string) {
	n.mu.Lock()
	defer n.mu.Unlock()

	text, ok := n.open[path]
	if !ok {
		return
	}

	delete(n.open, path)

	saved, err := n.open.ReadFile(path)
	if err != nil || !bytes.Equal(saved, text) {
		n.edited = append(n.edited, path)
	}
}

// Unsaved returns the text of the files that Edit holds.
func (n *Navigator) Unsaved() analysis.Overlay {
	n.mu.RLock()
	defer n.mu.RUnlock()

	return maps.Clone(n.open)
}

// Snapshot is a navigator held up to date and unchanged: whatever would change
// it waits until Release.
type Snapshot struct {
	n        *Navigator
	released sync.Once
}

// Snapshot returns n with every change made so far taken in. A goroutine must
// not take a second one before releasing the first.
func (n *Navigator) Snapshot() (*Snapshot, error) {
	for {
		n.mu.RLock()

		if !n.stale && len(n.edited) == 0 {
			return &Snapshot{n: n}, nil
		}

		n.mu.RUnlock()

		err := n.update()
		if err != nil {
			return nil, err
		}
	}
}

// Release ends the use of s, from any goroutine. Later calls do nothing.
func (s *Snapshot) Release() { s.released.Do(s.n.mu.RUnlock) }

// ReadFile returns the text of the file at path that lookups answer for.
func (s *Snapshot) ReadFile(path string) ([]byte, error) { return s.n.open.ReadFile(path) }

func (n *Navigator) update() error {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.refresh()
}

// refresh brings the modules up to date with disk, if they are stale, and with
// the edited files. n.mu must be held for writing.
func (n *Navigator) refresh() error {
	edited := slices.Compact(slices.Sorted(slices.Values(n.edited)))
	n.edited = nil

	if !n.stale && len(edited) == 0 {
		return nil
	}

	if !n.stale {
		return n.changed(edited)
	}

	defer n.loading()()

	dirs, err := moduleDirs(n.folders)
	if err != nil {
		return err
	}

	modules := make([]*module, len(dirs))

	for i, dir := range dirs {
		modules[i], err = n.load(dir)
		if err != nil {
			return err
		}
	}

	n.modules = modules
	n.goroot = ""
	n.goprivate = nil
	n.stale = false

	return nil
}

func (n *Navigator) loading() (done func()) {
	if n.Loading == nil {
		return func() {}
	}

	return n.Loading()
}

func (n *Navigator) load(dir string) (*module, error) {
	set, err := analysis.LoadNavigationSet(dir, analysis.DefaultBuildConfig(), n.open, n.logger)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", dir, err)
	}

	return &module{dir: dir, set: set, updater: watch.NewUpdater(set, n.logger)}, nil
}

// moduleDirs returns the folders at and below each of folders that hold a
// go.mod, longest path first. For one without any it is the closest one above,
// or else the folder itself.
func moduleDirs(folders []string) ([]string, error) {
	var out []string

	for _, folder := range folders {
		_, err := os.Stat(folder)
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed, and the client has yet to say so
		}

		dirs, err := analysis.ModuleDirs(folder)
		if err != nil {
			return nil, fmt.Errorf("module dirs: %w", err)
		}

		if len(dirs) == 0 {
			dirs = []string{folder}

			above := analysis.GoModFile(folder)
			if above != "" {
				dirs = []string{filepath.Dir(above)}
			}
		}

		out = append(out, dirs...)
	}

	slices.SortFunc(out, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b)) })

	return slices.Compact(out), nil
}

// Prepare loads the modules and checks the packages they depend on, which the
// first lookup otherwise waits for. It holds n for one module at a time, so
// that edits do not wait for all of them.
func (n *Navigator) Prepare() error {
	for i := 0; ; i++ {
		s, err := n.Snapshot()
		if err != nil {
			return err
		}

		if i >= len(n.modules) {
			s.Release()
			return nil
		}

		n.modules[i].set.Primary().WarmExternals()
		s.Release()
	}
}

// Concerns returns those of paths, created, edited or removed on disk, that
// lookups can depend on: Go and module files, and the folders that hold or held
// some.
func (n *Navigator) Concerns(paths []string) []string {
	n.mu.RLock()
	defer n.mu.RUnlock()

	return slices.DeleteFunc(slices.Clone(paths), func(path string) bool {
		files, reload := n.expand([]string{path})
		return len(files) == 0 && !reload
	})
}

// Altered returns the paths, of those that may have changed, which do not read
// as the modules hold them.
func (n *Navigator) Altered(paths []string) []string {
	n.mu.RLock()
	defer n.mu.RUnlock()

	return slices.DeleteFunc(slices.Clone(paths), n.holdsTextOf)
}

// holdsTextOf reports whether every module that has the Go file at path has the
// text it reads as now. n.mu must be held.
func (n *Navigator) holdsTextOf(path string) bool {
	if n.stale || !strings.HasSuffix(path, ".go") {
		return false
	}

	content, err := n.open.ReadFile(path)
	if err != nil {
		return false
	}

	held := false

	for _, m := range n.modules {
		file := m.set.Sources().File(path)
		if file == nil {
			continue
		}

		if !bytes.Equal(file.Content, content) {
			return false
		}

		held = true
	}

	return held
}

// Changed takes in files and folders that were created, edited or removed on disk.
func (n *Navigator) Changed(paths []string) error {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.changed(paths)
}

func (n *Navigator) changed(paths []string) error {
	paths, reload := n.expand(paths)
	if n.stale || reload || slices.ContainsFunc(paths, analysis.IsModuleFile) {
		n.stale = true
		return n.refresh()
	}

	for i, m := range n.modules {
		holdsError := slices.ContainsFunc(paths, func(path string) bool { return m.set.HoldsListingError(filepath.Dir(path)) })
		outside := n.dependencies(m, paths)

		if holdsError || len(outside) > 0 && !m.set.SyncDependencies(outside) {
			done := n.loading()
			fresh, err := n.load(m.dir)

			done()

			if err != nil {
				n.stale = true
				return err
			}

			n.modules[i] = fresh

			continue
		}

		var events []watch.ChangeEvent

		for _, path := range paths {
			if n.moduleOf(path) == m {
				events = append(events, watch.ChangeEvent{Path: path, Op: fsnotify.Write})
			}
		}

		if len(events) > 0 {
			m.updater.HandleChanges(events)
		}
	}

	return nil
}

// expand replaces each folder among paths, there or gone, by the .go and module
// files it holds or held. reload reports that one is, or holds, a folder that
// is searched.
func (n *Navigator) expand(paths []string) (files []string, reload bool) {
	for _, path := range paths {
		if strings.HasSuffix(path, ".go") || analysis.IsModuleFile(path) {
			files = append(files, path)
			continue
		}

		holds := func(dir string) bool { return within(path, dir) }
		reload = reload || slices.ContainsFunc(n.folders, holds) ||
			slices.ContainsFunc(n.modules, func(m *module) bool { return holds(m.dir) })

		files = append(files, n.knownBelow(path)...)
		files = append(files, filesBelow(path)...)
	}

	slices.Sort(files)

	return slices.Compact(files), reload
}

// within reports whether path is dir or lies below it.
func within(dir, path string) bool {
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}

// knownBelow returns the loaded files at and below dir.
func (n *Navigator) knownBelow(dir string) []string {
	var out []string

	for _, m := range n.modules {
		tree := m.set.Sources()
		for _, d := range tree.Dirs() {
			if !within(dir, d) {
				continue
			}

			for _, f := range tree.Dir(d) {
				out = append(out, f.Path)
			}
		}
	}

	return out
}

// filesBelow returns the .go and module files now below dir.
func filesBelow(dir string) []string {
	var out []string

	// What cannot be read, as what is gone, holds nothing to search.
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil //nolint:nilerr // see above
		case d.IsDir() && analysis.InSkippedDir(dir, path):
			return filepath.SkipDir
		case !d.IsDir() && (strings.HasSuffix(path, ".go") || analysis.IsModuleFile(path)):
			out = append(out, path)
		}

		return nil
	})

	return out
}

// dependencies returns those of paths that belong to a package m uses and
// another module, or none, holds, each with its import path or "".
func (n *Navigator) dependencies(m *module, paths []string) map[string]string {
	found := make(map[string]string)

	for _, path := range paths {
		holder := n.moduleOf(path)
		if holder == m || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}

		dir, importPath := filepath.Dir(path), ""
		if holder != nil {
			importPath = analysis.ComputeImportPath(holder.set.Primary().Workspace, dir)
		}

		if m.set.DependsOn(dir, importPath) {
			found[path] = importPath
		}
	}

	return found
}

// moduleOf returns the innermost module path lies in, or nil.
func (n *Navigator) moduleOf(path string) *module {
	for _, m := range n.modules {
		if strings.HasPrefix(path, m.dir+string(filepath.Separator)) {
			return m
		}
	}

	return nil
}

// moduleOfDir returns the innermost module that holds the files of dir, or nil.
func (n *Navigator) moduleOfDir(dir string) *module {
	return n.moduleOf(filepath.Join(dir, "x.go"))
}

// source is a type-checked file.
type source struct {
	view *analysis.View
	dep  *analysis.Dependency // the file's package when it is outside the workspace
	fset *token.FileSet
	file *ast.File
	info *gotypes.Info
	pkg  string // import path
}

// source returns the file at path as the host's build configuration sees it,
// or the first other one that includes it. The caller calls done once it no
// longer reads the file.
func (n *Navigator) source(ctx context.Context, path string) (src *source, done func(), err error) {
	err = ctx.Err()
	if err != nil {
		return nil, nil, err
	}

	src, err = n.ownSource(ctx, path)
	if err != nil || src != nil {
		return src, func() {}, err
	}

	n.depMu.Lock()

	defer func() {
		if done == nil {
			n.depMu.Unlock()
		}
	}()

	err = ctx.Err()
	if err != nil {
		return nil, nil, err
	}

	src = n.dependencySource(path)
	if src == nil {
		return nil, nil, fmt.Errorf("%w %s", ErrNotIncluded, path)
	}

	return src, n.depMu.Unlock, nil
}

// ownSource returns the file at path in a workspace, or nil.
func (n *Navigator) ownSource(ctx context.Context, path string) (*source, error) {
	m := n.moduleOf(path)
	if m != nil {
		src := workspaceSource(m.set.Primary(), path)
		if src != nil {
			return src, nil
		}

		views, err := m.set.Views()
		if err != nil {
			return nil, fmt.Errorf("build configurations: %w", err)
		}

		for _, v := range views {
			err := ctx.Err()
			if err != nil {
				return nil, err
			}

			src := workspaceSource(v, path)
			if src != nil {
				return src, nil
			}
		}
	}

	return nil, nil //nolint:nilnil // not a workspace file
}

// dependencySource returns the file at path in a package outside the
// workspaces, or nil. n.depMu must be held.
func (n *Navigator) dependencySource(path string) *source {
	for _, m := range n.modules {
		v := m.set.Primary()

		dep := v.DependencyOf(path)
		if dep == nil {
			continue
		}

		files, info := dep.Inspect()
		if files[path] != nil {
			return &source{view: v, dep: dep, fset: v.Workspace.FileSet, file: files[path], info: info, pkg: dep.Path()}
		}
	}

	return nil
}

func workspaceSource(v *analysis.View, path string) *source {
	pkg := v.Workspace.Packages[filepath.Dir(path)]
	if pkg == nil {
		return nil
	}

	name := filepath.Base(path)

	file := pkg.Files[name]
	if file == nil {
		file = pkg.TestFiles[name]
	}

	if file == nil {
		return nil
	}

	v.Parser.EnsureTypeChecked(v.Workspace, pkg)

	return &source{view: v, fset: v.Workspace.FileSet, file: file.AST, info: pkg.TypesInfo, pkg: pkg.ImportPath}
}

// identAt returns the identifier at offset, or the one that ends there.
func (s *source) identAt(offset int) (*ast.Ident, error) {
	var found *ast.Ident

	pos := s.fset.File(s.file.FileStart).Pos(offset)

	ast.Inspect(s.file, func(node ast.Node) bool {
		id, ok := node.(*ast.Ident)
		if ok && id.Pos() <= pos && pos <= id.End() {
			found = id
		}

		return found == nil
	})

	if found == nil || found == s.file.Name {
		return nil, ErrNoIdentifier
	}

	return found, nil
}

// Definition returns where the identifier at offset of the file at path is
// declared, or the files of the package whose import path is there. It is
// ErrNoIdentifier when neither is there or the identifier was not resolved.
func (s *Snapshot) Definition(ctx context.Context, path string, offset int) ([]Location, error) {
	n := s.n

	src, done, err := n.source(ctx, path)
	if err != nil {
		return nil, err
	}
	defer done()

	if src.clauseAt(offset) {
		return []Location{n.packageDefinition(src)}, nil
	}

	spec := src.importAt(offset)
	if spec != nil {
		return n.packageFiles(src, strings.Trim(spec.Path.Value, "`\""))
	}

	id, err := src.identAt(offset)
	if err != nil {
		return nil, err
	}

	// An embedded field is both; its type is the more useful answer.
	obj := src.info.Uses[id]
	if obj == nil {
		obj = src.info.Defs[id]
	}

	var at Location

	switch {
	case obj == nil:
		at, err = src.typeSwitchVar(id)
	case isBuiltin(obj):
		at, err = n.builtin(obj)
	default:
		at, err = src.locate(obj)
	}

	if err != nil {
		return nil, err
	}

	return []Location{at}, nil
}

// importAt returns the import whose path is at offset, or nil.
func (s *source) importAt(offset int) *ast.ImportSpec {
	pos := s.fset.File(s.file.FileStart).Pos(offset)

	for _, spec := range s.file.Imports {
		if spec.Path.Pos() <= pos && pos <= spec.Path.End() {
			return spec
		}
	}

	return nil
}

// span returns the place of node, which is in s.
func (s *source) span(node ast.Node) Location {
	f := s.fset.File(node.Pos())
	return Location{Path: f.Name(), Offset: f.Offset(node.Pos()), End: f.Offset(node.End())}
}

// typeSwitchVar returns the place of id if it is the x of "switch x := y.(type)".
// go/types has no object for it, but declares one at its position in each clause.
func (s *source) typeSwitchVar(id *ast.Ident) (Location, error) {
	_, defines := s.info.Defs[id]
	if !defines || id.Name == "_" {
		return Location{}, ErrNoIdentifier
	}

	return s.span(id), nil
}

// References returns the declaration and the uses of what the identifier at
// offset of the file at path denotes, a field rather than its type where it
// is both. At an import path that is the package's name in the file. It is
// ErrNoIdentifier when there is none or it was not resolved.
func (s *Snapshot) References(ctx context.Context, path string, offset int) (*References, error) {
	n := s.n

	src, done, err := n.source(ctx, path)
	if err != nil {
		return nil, err
	}
	defer done()

	if src.clauseAt(offset) {
		return n.packageReferences(ctx, src)
	}

	obj, name, declared, err := src.declared(offset)
	if err != nil {
		return nil, err
	}

	target := src.pkg
	if obj != nil {
		target = obj.Pkg().Path()
	}

	d := analysis.Declaration{Name: name, Path: declared.Path, Offset: declared.Offset, PkgPath: target}
	views, home := n.views(src, path, declared.Path)

	uses, err := reach(ctx, views, home, src.own(), obj, d, n.declares, usesIn)
	if err != nil {
		return nil, err
	}

	return &References{Declarations: []Location{declared}, Uses: uses}, nil
}

// views returns the view of each module to search from src, the file at path,
// and the index of the one of the module declaredAt is in, or -1.
func (n *Navigator) views(src *source, path, declaredAt string) (views []*analysis.View, home int) {
	views, home = make([]*analysis.View, len(n.modules)), -1

	for i, m := range n.modules {
		views[i] = m.set.Primary()
		if m == n.moduleOf(path) {
			views[i] = src.view
		}

		if m == n.moduleOf(declaredAt) {
			home = i
		}
	}

	return views, home
}

// own is the view that checked src's objects, or nil for a dependency, whose
// check is one of its own.
func (s *source) own() *analysis.View {
	if s.dep != nil {
		return nil
	}

	return s.view
}

// finder returns the places in v's workspace that name what is declared at declarations.
type finder func(ctx context.Context, v *analysis.View, declarations []analysis.Declaration) ([]Location, error)

// reach returns what find reports in each of views for d, and for the methods
// it stands for through an interface if obj, checked in own, is a method. home
// is the index of the view of the module that declares it.
func reach(
	ctx context.Context, views []*analysis.View, home int, own *analysis.View, obj gotypes.Object, d analysis.Declaration,
	declares func(pkgPath string) bool, find finder,
) ([]Location, error) {
	searched := []analysis.Declaration{d}

	var outside []analysis.Declaration // methods of interfaces no module declares

	viaError := false // the method also stands for the Error of the language's error

	for _, v := range views {
		found, isError, err := corresponding(ctx, v, v == own, obj, d.PkgPath)
		if err != nil {
			return nil, err
		}

		viaError = viaError || isError

		for _, d := range found {
			if declares(d.PkgPath) {
				searched = append(searched, d)
			} else {
				outside = append(outside, d)
			}
		}
	}

	var out []Location

	dir := filepath.Dir(d.Path)

	for i, v := range views {
		uses, err := find(ctx, v, searched)
		if err != nil {
			return nil, err
		}

		out = append(out, uses...)

		if i != home {
			continue
		}

		if viaError {
			out = append(out, errorCallsIn(v, dir)...)
		}

		uses, err = find(ctx, v, outside)
		if err != nil {
			return nil, err
		}

		for _, use := range uses {
			if filepath.Dir(use.Path) == dir {
				out = append(out, use)
			}
		}
	}

	sortLocations(out)

	return slices.Compact(out), nil
}

func sortLocations(locations []Location) {
	slices.SortFunc(locations, func(a, b Location) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Offset, b.Offset))
	})
}

// declared returns what References searches for at offset, its name and where
// it is declared. The object is nil for an import and a type switch variable.
func (s *source) declared(offset int) (obj gotypes.Object, name string, at Location, err error) {
	spec := s.importAt(offset)
	if spec != nil && spec.Name != nil {
		return nil, spec.Name.Name, s.span(spec.Name), nil
	}

	if spec != nil {
		// Without an object, as in a dependency, nothing in a workspace uses it.
		imported := s.info.Implicits[spec]
		if imported != nil {
			name = imported.Name()
		}

		return nil, name, s.span(spec.Path), nil
	}

	id, err := s.identAt(offset)
	if err != nil {
		return nil, "", Location{}, err
	}

	obj = s.info.Defs[id]
	if obj == nil {
		obj = s.info.Uses[id]
	}

	if obj == nil {
		at, err = s.typeSwitchVar(id)
		return nil, id.Name, at, err
	}

	if isBuiltin(obj) {
		return nil, "", Location{}, fmt.Errorf("references to the builtin %s are not supported", obj.Name())
	}

	at, err = s.locate(obj)

	return obj, obj.Name(), at, err
}

// declares reports whether one of the modules holds the package pkgPath.
func (n *Navigator) declares(pkgPath string) bool {
	return slices.ContainsFunc(n.modules, func(m *module) bool {
		_, ok := m.set.Primary().Workspace.ImportToPath[pkgPath]
		return ok
	})
}

// corresponding returns the methods v knows that obj, declared in pkgPath and
// checked by v if own is set, stands for if it is a method. isError reports that one is
// the language's error.Error, which has no declaration to search for.
func corresponding(ctx context.Context, v *analysis.View, own bool, obj gotypes.Object, pkgPath string) (out []analysis.Declaration, isError bool, err error) {
	method, ok := obj.(*gotypes.Func)
	if !ok || method.Signature().Recv() == nil {
		return nil, false, nil
	}

	pkg := v.TypesPackage(pkgPath)
	if pkg == nil {
		return nil, false, nil
	}

	if !own {
		method = sameMethod(pkg, method)
	}

	if method == nil {
		return nil, false, nil
	}

	err = checkAll(ctx, v)
	if err != nil {
		return nil, false, err
	}

	for _, m := range refactor.CorrespondingMethods(v.Workspace, method) {
		if m.Pkg() == nil {
			isError = true
			continue
		}

		f := v.Workspace.FileSet.File(m.Pos())
		out = append(out, analysis.Declaration{Name: m.Name(), Path: f.Name(), Offset: f.Offset(m.Pos()), PkgPath: m.Pkg().Path()})
	}

	return out, isError, nil
}

// errorCallsIn returns the uses of the language's error.Error in the package at dir.
func errorCallsIn(v *analysis.View, dir string) []Location {
	pkg := v.Workspace.Packages[dir]
	if pkg == nil {
		return nil
	}

	v.Parser.EnsureTypeChecked(v.Workspace, pkg)

	builtin := gotypes.Universe.Lookup("error").Type().Underlying().(*gotypes.Interface).Method(0)

	var out []Location

	for id, obj := range pkg.TypesInfo.Uses {
		if obj == builtin {
			f := v.Workspace.FileSet.File(id.Pos())
			out = append(out, Location{Path: f.Name(), Offset: f.Offset(id.Pos()), End: f.Offset(id.End())})
		}
	}

	return out
}

func checkAll(ctx context.Context, v *analysis.View) error {
	return v.Parser.EnsureAllTypeCheckedContext(ctx, v.Workspace)
}

// usesIn returns the uses in v's workspace of what is declared at declarations.
func usesIn(ctx context.Context, v *analysis.View, declarations []analysis.Declaration) ([]Location, error) {
	idx, err := indexFor(ctx, v, declarations)
	if idx == nil {
		return nil, err
	}

	var uses []Location

	for _, d := range declarations {
		for _, o := range idx.Occurrences(d) {
			if !o.IsDeclaration {
				uses = append(uses, Location{Path: o.Path, Offset: o.Offset, End: o.End})
			}
		}
	}

	return uses, nil
}

// indexFor returns v's reference index with every package checked, or nil when
// v knows the package of none of declarations.
func indexFor(ctx context.Context, v *analysis.View, declarations []analysis.Declaration) (*analysis.ReferenceIndex, error) {
	known := slices.ContainsFunc(declarations, func(d analysis.Declaration) bool { return v.TypesPackage(d.PkgPath) != nil })
	if !known {
		return nil, nil //nolint:nilnil // nothing to search
	}

	err := checkAll(ctx, v)
	if err != nil {
		return nil, err
	}

	idx, err := v.ReferenceIndex()
	if err != nil {
		return nil, fmt.Errorf("uses: %w", err)
	}

	return idx, nil
}

// sameMethod returns pkg's own object for method, which was checked
// elsewhere, or nil when its receiver is not of a named type.
func sameMethod(pkg *gotypes.Package, method *gotypes.Func) *gotypes.Func {
	t := method.Signature().Recv().Type()

	ptr, ok := t.(*gotypes.Pointer)
	if ok {
		t = ptr.Elem()
	}

	named, ok := t.(*gotypes.Named)
	if !ok {
		return nil
	}

	own := pkg.Scope().Lookup(named.Obj().Name())
	if own == nil {
		return nil
	}

	obj, _, _ := gotypes.LookupFieldOrMethod(own.Type(), true, pkg, method.Name())
	found, _ := obj.(*gotypes.Func)

	return found
}
