// Package navigation answers where a Go identifier is declared and where it is
// used, given its place in a file. It only reads: code that does not compile
// is searched as far as it can be understood.
package navigation

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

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

// References is where an object is declared and where it is used. Uses of a
// method include those of the methods it stands for through an interface, for an
// interface no module declares only in the method's own package.
type References struct {
	Declaration Location
	Uses        []Location // by path and offset, only in the workspace
}

// Navigator looks up identifiers in the modules at and below a folder. It is
// not safe for concurrent use.
type Navigator struct {
	root    string
	logger  *slog.Logger
	stale   bool      // modules must be loaded again before they are used
	modules []*module // a nested module before the one around it
	goroot  string    // set on first use

	open   analysis.Overlay // unsaved text of files
	edited []string         // files whose text in open the modules lack
}

type module struct {
	dir     string
	set     *analysis.WorkspaceSet
	updater *watch.WorkspaceUpdater
}

// New returns a navigator of the modules at and below root, an absolute path,
// or of the module around it when there are none. They are loaded by the first
// call that needs them, and by the next one if that fails.
func New(root string, logger *slog.Logger) *Navigator {
	return &Navigator{root: filepath.Clean(root), logger: logger, stale: true, open: make(analysis.Overlay)}
}

// Edit makes content, which may not be saved, the text of the .go file at path
// until Close. The next lookup takes it in.
func (n *Navigator) Edit(path string, content []byte) {
	if !strings.HasSuffix(path, ".go") {
		return
	}

	before, err := n.ReadFile(path)
	n.open[path] = content

	if err != nil || !bytes.Equal(before, content) {
		n.edited = append(n.edited, path)
	}
}

// Close makes the text of the file at path what is on disk again.
func (n *Navigator) Close(path string) {
	text, ok := n.open[path]
	if !ok {
		return
	}

	delete(n.open, path)

	saved, err := n.ReadFile(path)
	if err != nil || !bytes.Equal(saved, text) {
		n.edited = append(n.edited, path)
	}
}

// ReadFile returns the text of the file at path that lookups answer for.
func (n *Navigator) ReadFile(path string) ([]byte, error) { return n.open.ReadFile(path) }

// refresh brings the modules up to date with disk, if they are stale, and with
// the edited files.
func (n *Navigator) refresh() error {
	edited := slices.Compact(slices.Sorted(slices.Values(n.edited)))
	n.edited = nil

	if !n.stale && len(edited) == 0 {
		return nil
	}

	if !n.stale {
		return n.Changed(edited)
	}

	dirs, err := moduleDirs(n.root)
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
	n.stale = false

	return nil
}

func (n *Navigator) load(dir string) (*module, error) {
	set, err := analysis.LoadNavigationSet(dir, analysis.DefaultBuildConfig(), n.open, n.logger)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", dir, err)
	}

	return &module{dir: dir, set: set, updater: watch.NewUpdater(set, n.logger)}, nil
}

// moduleDirs returns the folders at and below root that hold a go.mod,
// longest path first. When none does it is the closest one above, or else root.
func moduleDirs(root string) ([]string, error) {
	dirs, err := analysis.ModuleDirs(root)
	if err != nil {
		return nil, fmt.Errorf("module dirs: %w", err)
	}

	if len(dirs) > 0 {
		slices.SortFunc(dirs, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
		return dirs, nil
	}

	above := analysis.GoModFile(root)
	if above != "" {
		return []string{filepath.Dir(above)}, nil
	}

	return []string{root}, nil
}

// Prepare loads the modules and checks the packages they depend on, which the
// first lookup otherwise waits for.
func (n *Navigator) Prepare() error {
	err := n.refresh()
	if err != nil {
		return err
	}

	for _, m := range n.modules {
		m.set.Primary().WarmExternals()
	}

	return nil
}

// Changed takes in files that were created, edited or removed on disk.
func (n *Navigator) Changed(paths []string) error {
	if n.stale || slices.ContainsFunc(paths, isModuleFile) {
		n.stale = true
		return n.refresh()
	}

	for i, m := range n.modules {
		if n.dependsOn(m, paths) {
			fresh, err := n.load(m.dir)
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

// dependsOn reports whether m uses a package that one of paths belongs to
// and another module, or none, holds.
func (n *Navigator) dependsOn(m *module, paths []string) bool {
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
			return true
		}
	}

	return false
}

func isModuleFile(path string) bool {
	switch filepath.Base(path) {
	case "go.mod", "go.sum", "go.work", "go.work.sum":
		return true
	}

	return false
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
// or the first other one that includes it.
func (n *Navigator) source(path string) (*source, error) {
	err := n.refresh()
	if err != nil {
		return nil, err
	}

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
			src := workspaceSource(v, path)
			if src != nil {
				return src, nil
			}
		}
	}

	for _, m := range n.modules {
		v := m.set.Primary()

		dep := v.DependencyOf(path)
		if dep == nil {
			continue
		}

		files, info := dep.Inspect()
		if files[path] != nil {
			return &source{view: v, dep: dep, fset: v.Workspace.FileSet, file: files[path], info: info, pkg: dep.Path()}, nil
		}
	}

	return nil, fmt.Errorf("no package includes %s", path)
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
func (n *Navigator) Definition(path string, offset int) ([]Location, error) {
	src, err := n.source(path)
	if err != nil {
		return nil, err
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
func (n *Navigator) References(path string, offset int) (*References, error) {
	src, err := n.source(path)
	if err != nil {
		return nil, err
	}

	obj, name, declared, err := src.declared(offset)
	if err != nil {
		return nil, err
	}

	target := src.pkg
	if obj != nil {
		target = obj.Pkg().Path()
	}

	refs := &References{Declaration: declared}
	home := n.moduleOf(declared.Path)

	views := make([]*analysis.View, len(n.modules))
	for i, m := range n.modules {
		views[i] = m.set.Primary()
		if m == n.moduleOf(path) {
			views[i] = src.view
		}
	}

	searched := []analysis.Declaration{{Name: name, Path: declared.Path, Offset: declared.Offset, PkgPath: target}}

	var outside []analysis.Declaration // methods of interfaces no module declares

	viaError := false // the method also stands for the Error of the language's error

	for _, v := range views {
		found, isError := corresponding(v, src, obj, target)
		viaError = viaError || isError

		for _, d := range found {
			if n.declares(d.PkgPath) {
				searched = append(searched, d)
			} else {
				outside = append(outside, d)
			}
		}
	}

	for i, m := range n.modules {
		uses, err := usesIn(views[i], searched)
		if err != nil {
			return nil, err
		}

		refs.Uses = append(refs.Uses, uses...)

		if m != home {
			continue
		}

		if viaError {
			refs.Uses = append(refs.Uses, errorCallsIn(views[i], filepath.Dir(declared.Path))...)
		}

		uses, err = usesIn(views[i], outside)
		if err != nil {
			return nil, err
		}

		for _, use := range uses {
			if filepath.Dir(use.Path) == filepath.Dir(declared.Path) {
				refs.Uses = append(refs.Uses, use)
			}
		}
	}

	slices.SortFunc(refs.Uses, func(a, b Location) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Offset, b.Offset))
	})
	refs.Uses = slices.Compact(refs.Uses)

	return refs, nil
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

// corresponding returns the methods v knows that obj, found in src and
// declared in pkgPath, stands for if it is a method. isError reports that one is
// the language's error.Error, which has no declaration to search for.
func corresponding(v *analysis.View, src *source, obj gotypes.Object, pkgPath string) (out []analysis.Declaration, isError bool) {
	method, ok := obj.(*gotypes.Func)
	if !ok || method.Signature().Recv() == nil {
		return nil, false
	}

	pkg := v.TypesPackage(pkgPath)
	if pkg == nil {
		return nil, false
	}

	if src.view != v || src.dep != nil {
		method = sameMethod(pkg, method)
	}

	if method == nil {
		return nil, false
	}

	checkAll(v)

	for _, m := range refactor.CorrespondingMethods(v.Workspace, method) {
		if m.Pkg() == nil {
			isError = true
			continue
		}

		f := v.Workspace.FileSet.File(m.Pos())
		out = append(out, analysis.Declaration{Name: m.Name(), Path: f.Name(), Offset: f.Offset(m.Pos()), PkgPath: m.Pkg().Path()})
	}

	return out, isError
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

func checkAll(v *analysis.View) {
	v.Parser.EnsureAllTypeChecked(v.Workspace)
}

// usesIn returns the uses in v's workspace of what is declared at declarations.
func usesIn(v *analysis.View, declarations []analysis.Declaration) ([]Location, error) {
	known := slices.ContainsFunc(declarations, func(d analysis.Declaration) bool { return v.TypesPackage(d.PkgPath) != nil })
	if !known {
		return nil, nil
	}

	checkAll(v)

	idx, err := v.ReferenceIndex()
	if err != nil {
		return nil, fmt.Errorf("uses: %w", err)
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
