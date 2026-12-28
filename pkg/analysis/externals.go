package analysis

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"golang.org/x/tools/go/gcexportdata"
	"golang.org/x/tools/go/packages"
)

// externalSet holds the packages the loads of one build configuration listed.
// Each gets its types when first imported: from the export data in the build
// cache if it was listed with any, else from source without function bodies.
type externalSet struct {
	fset    *token.FileSet
	overlay Overlay
	sizes   gotypes.Sizes // of the configuration's architecture, as go/packages checks with

	// mu serializes type-checking; views that fell back to another view's set
	// import from it concurrently.
	mu     sync.Mutex
	byID   map[string]*externalPackage
	byPath map[string]*externalPackage
	types  map[string]*gotypes.Package // by package path, shared by everything read from export data

	inspected *inspected // the last package Inspect was called on, or nil
}

// externalPackage is one listed package and, once checked, its types.
type externalPackage struct {
	meta    *packages.Package
	export  string   // path of the export data, empty without any that can be read
	sources []string // paths of the files to check
	imports map[string]*externalPackage
	files   []*ast.File     // parsed and not yet checked
	parsed  []*token.File   // those the types were checked from
	methods func() []string // set by interfaceMethods

	types    *gotypes.Package
	checking bool
	checked  bool
}

func newExternalSet(tree *SourceTree, goarch string) *externalSet {
	return &externalSet{
		fset:    tree.fset,
		overlay: tree.overlay,
		sizes:   gotypes.SizesFor("gc", goarch),
		byID:    make(map[string]*externalPackage),
		byPath:  make(map[string]*externalPackage),
		types:   make(map[string]*gotypes.Package),
	}
}

// addAll indexes roots and everything they import by import path. A package
// listed before keeps its types. Of several listed variants of one path, the
// one compiled for no test is kept.
func (s *externalSet) addAll(roots []*packages.Package) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, root := range roots {
		s.add(root)
	}
}

func (s *externalSet) add(meta *packages.Package) *externalPackage {
	if meta == nil {
		return nil
	}

	n := s.byID[meta.ID]
	if n != nil {
		return n
	}

	// Only a listing that asked for no compiled files comes without them.
	sources := meta.CompiledGoFiles
	if len(sources) == 0 {
		sources = meta.GoFiles
	}

	n = &externalPackage{meta: meta, export: meta.ExportFile, sources: sources, imports: make(map[string]*externalPackage, len(meta.Imports))}
	s.byID[meta.ID] = n

	prev := s.byPath[meta.PkgPath]
	if prev == nil || meta.ID == meta.PkgPath {
		s.byPath[meta.PkgPath] = n
	}

	for path, dep := range meta.Imports {
		n.imports[path] = s.add(dep)
	}

	return n
}

// lists reports whether the load listed path. A nil set lists nothing.
func (s *externalSet) lists(path string) bool {
	return s != nil && s.byPath[path] != nil //nolint:nilreceiver // nil until the externals are listed
}

// hasDir reports whether the load listed the package in dir. A nil set lists nothing.
func (s *externalSet) hasDir(dir string) bool {
	if s == nil { //nolint:nilreceiver // nil until the externals are listed
		return false
	}

	for _, n := range s.byPath {
		if len(n.sources) > 0 && filepath.Dir(n.sources[0]) == dir {
			return true
		}
	}

	return false
}

// unread reports whether the load listed path and could not read it. A nil set
// lists nothing.
func (s *externalSet) unread(path string) bool {
	return s.lists(path) && s.byPath[path].listingError() != nil
}

// errNotListed reports that the load gave no types for a path.
var errNotListed = errors.New("package not listed")

// lookup returns the types of the package listed for path, or errNotListed when
// the load listed none or carried no complete types for it. A package the load listed but could not read is another
// error. A nil set lists nothing.
func (s *externalSet) lookup(path string) (*gotypes.Package, error) {
	if s == nil { //nolint:nilreceiver // nil until the externals are listed
		return nil, errNotListed
	}

	n := s.byPath[path]
	if n == nil {
		return nil, errNotListed
	}

	err := n.listingError()
	if err != nil {
		return nil, fmt.Errorf("lookup: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if !n.checked {
		s.parse(n)
		s.check(n)
	}

	if n.types == nil {
		return nil, errNotListed
	}

	return n.types, nil
}

// listingError returns why the load could not read n, which it then lists
// without a package name: its module is not in the module cache, the path
// names no package, or build constraints exclude every file.
func (n *externalPackage) listingError() error {
	if n.meta.Types != nil || n.meta.Name != "" {
		return nil
	}

	if len(n.meta.Errors) > 0 {
		return errors.New(n.meta.Errors[0].Msg)
	}

	return fmt.Errorf("the package listing has no name and no files for %s", n.meta.PkgPath)
}

// parse parses the files of n and of every unchecked package it reaches that
// has no export data.
func (s *externalSet) parse(n *externalPackage) {
	p := &externalParser{fset: s.fset, overlay: s.overlay, seen: make(map[*externalPackage]bool)}
	p.collect(n)

	next := make(chan parseJob, len(p.jobs))
	for _, job := range p.jobs {
		next <- job
	}

	close(next)

	var wg sync.WaitGroup
	for range workerCount(len(p.jobs)) {
		wg.Add(1)
		go p.work(next, &wg)
	}

	wg.Wait()
}

// parseJob is one file to parse into its slot of a package's files.
type parseJob struct {
	pkg  *externalPackage
	slot int
}

type externalParser struct {
	fset    *token.FileSet
	overlay Overlay
	seen    map[*externalPackage]bool
	jobs    []parseJob
}

func (p *externalParser) collect(n *externalPackage) {
	if n == nil || n.checked || p.seen[n] {
		return
	}

	p.seen[n] = true
	if n.meta.Types == nil && n.export == "" && n.files == nil {
		n.files = make([]*ast.File, len(n.sources))
		for i := range n.files {
			p.jobs = append(p.jobs, parseJob{pkg: n, slot: i})
		}
	}

	for _, dep := range n.imports {
		p.collect(dep)
	}
}

func (p *externalParser) work(next chan parseJob, wg *sync.WaitGroup) {
	defer wg.Done()

	for job := range next {
		job.pkg.files[job.slot] = p.overlay.parse(p.fset, job.pkg.sources[job.slot])
	}
}

// parse returns what could be parsed of the file at path, or nil when it cannot be read.
func (o Overlay) parse(fset *token.FileSet, path string) *ast.File {
	content, err := o.ReadFile(path)
	if err != nil {
		return nil
	}

	// A file with errors still yields the declarations that parsed.
	f, _ := parser.ParseFile(fset, path, content, parser.AllErrors|parser.SkipObjectResolution)

	return f
}

// check type-checks n after the packages it imports. s.mu must be held and n
// parsed.
func (s *externalSet) check(n *externalPackage) {
	if n.checked || n.checking {
		return
	}

	n.checking = true
	defer s.finish(n)

	switch {
	case n.meta.Types != nil:
		// The load already carries types.
		if n.meta.Types.Complete() {
			n.types = n.meta.Types
		}

		return
	case n.meta.PkgPath == "unsafe":
		n.types = gotypes.Unsafe
		return
	case n.export != "":
		err := s.readExport(n)
		if err == nil {
			return
		}

		n.export = ""
		s.parse(n)
	}

	var files []*ast.File
	for _, f := range n.files {
		if f != nil {
			files = append(files, f)
		}
	}

	n.types = gotypes.NewPackage(n.meta.PkgPath, n.meta.Name)
	s.types[n.meta.PkgPath] = n.types
	conf := gotypes.Config{
		Importer:         &externalImporter{set: s, pkg: n},
		IgnoreFuncBodies: true,
		FakeImportC:      true,
		Error:            ignoreTypeError,
		Sizes:            s.sizes,
	}
	_ = gotypes.NewChecker(&conf, s.fset, n.types, nil).Files(files)
}

// readExport takes the types of n from its export data, after those of the
// packages it imports: n's data holds only the parts of them it refers to.
func (s *externalSet) readExport(n *externalPackage) error {
	var imports []*gotypes.Package

	for _, dep := range n.imports {
		if dep == nil {
			continue
		}

		s.check(dep)

		if dep.types != nil {
			imports = append(imports, dep.types)
		}
	}

	f, err := os.Open(n.export)
	if err != nil {
		return fmt.Errorf("open export data: %w", err)
	}

	defer func() { _ = f.Close() }()

	// Go before 1.28 lists compiler archives, which only NewReader unpacks.
	r, err := gcexportdata.NewReader(f) //nolint:staticcheck
	if err != nil {
		return fmt.Errorf("find export data: %w", err)
	}

	pkg, err := gcexportdata.Read(r, s.fset, s.types, n.meta.PkgPath)
	if err != nil {
		return fmt.Errorf("read export data: %w", err)
	}

	// Export data names as imports every package it refers to, and no others.
	pkg.SetImports(imports)
	n.types = pkg

	return nil
}

// interfaceMethods returns the names of the methods that the package-level
// interfaces of the packages at paths declare, read from their source.
func (s *externalSet) interfaceMethods(paths []string) map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	var wg sync.WaitGroup

	found := make([][]string, len(paths))

	for i, path := range paths {
		n := s.byPath[path]
		if n == nil {
			continue
		}

		if n.methods == nil {
			n.methods = sync.OnceValue(func() []string { return declaredInterfaceMethods(n.sources) })
		}

		wg.Go(func() { found[i] = n.methods() })
	}

	wg.Wait()

	names := make(map[string]bool)

	for _, methods := range found {
		for _, name := range methods {
			names[name] = true
		}
	}

	return names
}

func declaredInterfaceMethods(sources []string) []string {
	c := &interfaceMethodCollector{names: make(map[string]bool)}

	for _, path := range sources {
		f, _ := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if f == nil {
			continue
		}

		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if ok && gen.Tok == token.TYPE {
				ast.Walk(c, gen)
			}
		}
	}

	return slices.Collect(maps.Keys(c.names))
}

func (s *externalSet) finish(n *externalPackage) {
	for _, f := range n.files {
		if f != nil {
			n.parsed = append(n.parsed, s.fset.File(f.FileStart))
		}
	}

	n.files = nil
	n.checking = false
	n.checked = true
}

// ignoreTypeError keeps go/types checking past the first error.
func ignoreTypeError(error) {}

// externalImporter resolves the imports of one external package as the load
// listed them.
type externalImporter struct {
	set *externalSet
	pkg *externalPackage
}

func (i *externalImporter) Import(path string) (*gotypes.Package, error) {
	if path == "unsafe" {
		return gotypes.Unsafe, nil
	}

	dep := i.pkg.imports[path]
	if dep == nil {
		return nil, fmt.Errorf("no metadata for %s", path)
	}

	err := dep.listingError()
	if err != nil {
		return nil, fmt.Errorf("import: %w", err)
	}

	i.set.check(dep)

	if dep.types == nil {
		return nil, fmt.Errorf("no types for %s", path)
	}

	return dep.types, nil
}
