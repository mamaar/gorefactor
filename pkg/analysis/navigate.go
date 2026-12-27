package analysis

import (
	"go/ast"
	gotypes "go/types"
	"slices"
)

// Declaration identifies a declared object across separately loaded sets, by
// what it is named, where that is written and the import path of its package.
type Declaration struct {
	Name    string
	Path    string
	Offset  int
	PkgPath string
}

// Occurrence is an identifier of a workspace file that declares or uses an object.
type Occurrence struct {
	Path          string
	Offset        int
	End           int
	IsDeclaration bool
}

// Occurrences returns the identifiers that declare or use the object declared
// at d, in the packages that were type-checked when idx was built.
func (idx *ReferenceIndex) Occurrences(d Declaration) []Occurrence {
	var out []Occurrence

	wi := idx.workspaceIdx

	// A file parsed both as a workspace and as a dependency file is in the
	// file set more than once.
	for f := range wi.fileSet.Iterate {
		if f.Name() != d.Path || d.Offset > f.Size() {
			continue
		}

		for _, e := range wi.findByID(ObjectID{pos: f.Pos(d.Offset), pkg: d.PkgPath, name: d.Name}) {
			tf := wi.fileSet.File(e.Pos)
			out = append(out, Occurrence{Path: e.File.Path, Offset: tf.Offset(e.Pos), End: tf.Offset(e.End), IsDeclaration: e.IsDeclaration})
		}
	}

	return out
}

// TypesPackage returns the checked package v resolves path to, a workspace
// package or a dependency, or nil.
func (v *View) TypesPackage(path string) *gotypes.Package {
	dir, ok := v.Workspace.ImportToPath[path]
	if ok {
		pkg := v.Workspace.Packages[dir]
		v.Parser.EnsureTypeChecked(v.Workspace, pkg)

		return pkg.TypesPkg
	}

	pkg, err := v.externals().lookup(path)
	if err != nil {
		return nil
	}

	return pkg
}

// externals returns v's third-party and standard packages, listing them on first use.
func (v *View) externals() *externalSet {
	imp := v.Parser.importer
	imp.extOnce.Do(imp.loadExternal)

	return imp.ext
}

// Dependency is a package outside the workspace that it imports, directly or not.
type Dependency struct {
	set *externalSet
	pkg *externalPackage
}

// Dependency returns the package v resolves the import path to outside the
// workspace, or nil.
func (v *View) Dependency(path string) *Dependency {
	s := v.externals()
	if !s.lists(path) {
		return nil
	}

	return &Dependency{set: s, pkg: s.byPath[path]}
}

// DependencyOf returns the package outside the workspace that file belongs to, or nil.
func (v *View) DependencyOf(file string) *Dependency {
	s := v.externals()
	if s == nil {
		return nil
	}

	for _, n := range s.byPath {
		if slices.Contains(n.sources, file) {
			return &Dependency{set: s, pkg: n}
		}
	}

	return nil
}

// Path returns the package's import path.
func (d *Dependency) Path() string { return d.pkg.meta.PkgPath }

// Files returns the paths of the package's source files.
func (d *Dependency) Files() []string { return d.pkg.sources }

// Import returns the package d's own import of path resolves to, or nil.
func (d *Dependency) Import(path string) *Dependency {
	n := d.pkg.imports[path]
	if n == nil {
		return nil
	}

	return &Dependency{set: d.set, pkg: n}
}

// inspected is a dependency checked with function bodies and full type information.
type inspected struct {
	pkg   *externalPackage
	files map[string]*ast.File
	info  *gotypes.Info
}

// Inspect type-checks the package with its function bodies and returns its
// files by path and what their identifiers denote. The result of the last
// package inspected is kept; another call for another package ends its use.
func (d *Dependency) Inspect() (map[string]*ast.File, *gotypes.Info) {
	s, n := d.set, d.pkg

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.inspected != nil && s.inspected.pkg == n {
		return s.inspected.files, s.inspected.info
	}

	if s.inspected != nil {
		for _, f := range s.inspected.files {
			s.fset.RemoveFile(s.fset.File(f.FileStart))
		}
	}

	s.parse(n)
	s.check(n)

	in := &inspected{
		pkg:   n,
		files: make(map[string]*ast.File),
		info: &gotypes.Info{
			Types:     make(map[ast.Expr]gotypes.TypeAndValue),
			Instances: make(map[*ast.Ident]gotypes.Instance),
			Defs:      make(map[*ast.Ident]gotypes.Object),
			Uses:      make(map[*ast.Ident]gotypes.Object),
		},
	}

	var files []*ast.File

	for _, name := range n.sources {
		f := s.overlay.parse(s.fset, name)
		if f != nil {
			in.files[name] = f
			files = append(files, f)
		}
	}

	conf := gotypes.Config{Importer: &externalImporter{set: s, pkg: n}, Error: ignoreTypeError, Sizes: s.sizes, FakeImportC: true}
	_, _ = conf.Check(n.meta.PkgPath, s.fset, files, in.info)
	s.inspected = in

	return in.files, in.info
}

// ReadFile returns the text of the file at path that v was built from.
func (v *View) ReadFile(path string) ([]byte, error) { return v.Parser.sources.overlay.ReadFile(path) }
