package analysis

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/version"
	"io/fs"
	"iter"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// ImportRank says where an importable package comes from, the preferred first.
type ImportRank int

const (
	FromWorkspace ImportRank = iota // the module itself, or one its go.work uses
	FromStandardLibrary
	FromRequirement
	FromIndirectRequirement
)

// Importable is a package that a file can import without a change of go.mod.
type Importable struct {
	Path string
	Rank ImportRank

	dir   string
	fixed bool // the directory never changes
}

// PackageIndex remembers what the directories that never change hold: those
// of the standard library and the module cache. It is safe for concurrent use.
type PackageIndex struct {
	mu       sync.Mutex
	listings map[string]map[string][]Importable // by directory and configuration, then name
	exports  map[string]map[string]bool         // by directory and configuration
	declared map[string][]string                // by directory
}

// ImportDirs says where the files of packages outside the workspace are, and
// how to read those inside.
type ImportDirs struct {
	GoRoot, ModCache string

	// Loaded returns the parsed files of a directory, or nil for one that has
	// not been loaded. Others are read through Overlay.
	Loaded  func(dir string) []*SourceFile
	Overlay Overlay
}

// addedIn is the release that added a standard package, for those since Go
// 1.21. A release after the last listed needs its packages added here.
var addedIn = map[string]string{
	"cmp": "go1.21", "log/slog": "go1.21", "maps": "go1.21", "slices": "go1.21", "testing/slogtest": "go1.21",
	"go/version": "go1.22", "math/rand/v2": "go1.22",
	"iter": "go1.23", "structs": "go1.23", "unique": "go1.23",
	"crypto/fips140": "go1.24", "crypto/hkdf": "go1.24", "crypto/mlkem": "go1.24", "crypto/pbkdf2": "go1.24",
	"crypto/sha3": "go1.24", "weak": "go1.24",
	"testing/synctest": "go1.25",
	"crypto/hpke":      "go1.26", "testing/cryptotest": "go1.26",
	"crypto/mldsa": "go1.27", "encoding/json/jsontext": "go1.27", "encoding/json/v2": "go1.27", "uuid": "go1.27",
}

// moduleRoot is a module as one that imports it sees it. The standard library
// has no path.
type moduleRoot struct {
	path, dir string
	rank      ImportRank
	fixed     bool
}

// ImportScope is what the files of one directory can import.
type ImportScope struct {
	index  *PackageIndex
	dirs   ImportDirs
	config BuildConfig
	self   string // import path of the directory, "" without a go.mod
	goLine string // the Go version of its go.mod, as "go1.22", or ""
	roots  []moduleRoot
	// borrowed are the modules that only others of the go.work require: what the
	// module imports of them builds, but taking more would change its go.mod.
	borrowed []moduleRoot

	missing ImportRank                         // the preferred of the requirements not downloaded
	listed  map[string]map[string][]Importable // as PackageIndex.listings, for what can change
	named   map[string][]string                // DeclaredNames, by import path
}

// Scope returns what the files in dir can import under config.
func (x *PackageIndex) Scope(dir string, config BuildConfig, dirs ImportDirs) (*ImportScope, error) {
	s := &ImportScope{index: x, dirs: dirs, config: config, missing: FromIndirectRequirement}

	mod := GoModFile(dir)
	if mod != "" {
		err := s.addModules(mod)
		if err != nil {
			return nil, fmt.Errorf("import scope: %w", err)
		}

		rel, err := filepath.Rel(filepath.Dir(mod), dir)
		if err != nil {
			return nil, fmt.Errorf("import scope: %w", err)
		}

		s.self = path.Join(s.roots[0].path, filepath.ToSlash(rel))
	}

	s.roots = append(s.roots, moduleRoot{dir: filepath.Join(dirs.GoRoot, "src"), rank: FromStandardLibrary, fixed: true})

	return s, nil
}

// addModules adds the module of the go.mod file at mod, those its go.work
// uses, and those it requires.
func (s *ImportScope) addModules(mod string) error {
	own := filepath.Dir(mod)

	content, err := os.ReadFile(mod)
	if err != nil {
		return err
	}

	file, err := modfile.Parse(mod, content, nil)
	if err != nil {
		return err
	}

	if file.Module == nil {
		return fmt.Errorf("%s names no module", mod)
	}

	if file.Go != nil {
		s.goLine = "go" + file.Go.Version
	}

	s.roots = append(s.roots, moduleRoot{path: file.Module.Mod.Path, dir: own, rank: FromWorkspace})
	replaced := make(map[module.Version]moduleRoot)
	s.replace(replaced, own, file.Replace)

	// A go.work builds each module at the highest version any of its own asks.
	selected := make(map[string]string)

	worked := GoWorkFile(own) != "" && os.Getenv("GOWORK") != "off" && !outsideGoWork(own)
	if worked {
		err := s.addWork(GoWorkFile(own), own, replaced, selected)
		if err != nil {
			return err
		}
	}

	_, err = os.Stat(filepath.Join(own, "vendor", "modules.txt"))
	vendored := err == nil && !worked

	for _, r := range file.Require {
		if slices.ContainsFunc(s.roots, func(root moduleRoot) bool { return root.path == r.Mod.Path }) {
			continue
		}

		if semver.Compare(selected[r.Mod.Path], r.Mod.Version) > 0 {
			r.Mod.Version = selected[r.Mod.Path]
		}

		root, ok := replaced[r.Mod]
		if !ok {
			root, ok = replaced[module.Version{Path: r.Mod.Path}]
		}

		if !ok {
			root = s.cached(r.Mod)
		}

		rank := FromRequirement
		if r.Indirect {
			rank = FromIndirectRequirement
		}

		// A module none of whose packages is used is not vendored.
		if vendored {
			root = moduleRoot{dir: filepath.Join(own, "vendor", filepath.FromSlash(r.Mod.Path))}
		} else if _, err := os.Stat(root.dir); errors.Is(err, fs.ErrNotExist) || root.dir == "" {
			s.missing = min(s.missing, rank)
		}

		root.path, root.rank = r.Mod.Path, rank

		s.roots = append(s.roots, root)
	}

	for path, release := range selected {
		if !slices.ContainsFunc(s.roots, func(root moduleRoot) bool { return root.path == path }) {
			s.borrow(replaced, module.Version{Path: path, Version: release})
		}
	}

	return nil
}

// borrow adds m, which another module requires, to those read but not listed.
func (s *ImportScope) borrow(replaced map[module.Version]moduleRoot, m module.Version) {
	root, ok := replaced[m]
	if !ok {
		root, ok = replaced[module.Version{Path: m.Path}]
	}

	if !ok {
		root = s.cached(m)
	}

	root.path = m.Path
	s.borrowed = append(s.borrowed, root)
}

func (s *ImportScope) addWork(work, own string, replaced map[module.Version]moduleRoot, selected map[string]string) error {
	content, err := os.ReadFile(work)
	if err != nil {
		return err
	}

	file, err := modfile.ParseWork(work, content, nil)
	if err != nil {
		return err
	}

	// Those of a go.work hold over those of a go.mod.
	s.replace(replaced, filepath.Dir(work), file.Replace)

	for _, use := range file.Use {
		dir := filepath.FromSlash(use.Path)
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(filepath.Dir(work), dir)
		}

		err := s.addUsed(dir, own, selected)
		if err != nil {
			return err
		}
	}

	return nil
}

// addUsed adds the module that a go.work uses at dir, and raises selected to
// the versions it requires.
func (s *ImportScope) addUsed(dir, own string, selected map[string]string) error {
	mod := filepath.Join(dir, "go.mod")

	content, err := os.ReadFile(mod)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return err
	}

	file, err := modfile.ParseLax(mod, content, nil)
	if err != nil {
		return err
	}

	for _, r := range file.Require {
		if semver.Compare(r.Mod.Version, selected[r.Mod.Path]) > 0 {
			selected[r.Mod.Path] = r.Mod.Version
		}
	}

	if dir != own && file.Module != nil {
		s.roots = append(s.roots, moduleRoot{path: file.Module.Mod.Path, dir: dir, rank: FromWorkspace})
	}

	return nil
}

// replace records where the modules that the file in dir replaces are.
func (s *ImportScope) replace(replaced map[module.Version]moduleRoot, dir string, replaces []*modfile.Replace) {
	for _, r := range replaces {
		if r.New.Version != "" {
			replaced[r.Old] = s.cached(r.New)
			continue
		}

		target := filepath.FromSlash(r.New.Path)
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}

		replaced[r.Old] = moduleRoot{dir: target}
	}
}

// cached is where the module cache holds m, whether or not it does.
func (s *ImportScope) cached(m module.Version) moduleRoot {
	escaped, errPath := module.EscapePath(m.Path)
	release, errVersion := module.EscapeVersion(m.Version)

	if errPath != nil || errVersion != nil {
		return moduleRoot{}
	}

	return moduleRoot{dir: filepath.Join(s.dirs.ModCache, filepath.FromSlash(escaped)+"@"+release), fixed: true}
}

// dirOf returns the directory of the package at importPath, or "".
func (s *ImportScope) dirOf(importPath string) string {
	var best *moduleRoot

	rest := ""

	for _, root := range slices.Concat(s.roots, s.borrowed) {
		after, ok := strings.CutPrefix(importPath, root.path)
		standard := root.path == ""
		below := ok && (after == "" || after[0] == '/')

		if standard {
			first, _, _ := strings.Cut(importPath, "/")
			after, below = "/"+importPath, !strings.Contains(first, ".")
		}

		if below && (best == nil || len(root.path) > len(best.path)) {
			best, rest = &root, after
		}
	}

	if best == nil || best.dir == "" {
		return ""
	}

	dir := filepath.Join(best.dir, filepath.FromSlash(rest))
	for d := dir; len(d) > len(best.dir); d = filepath.Dir(d) {
		if HasGoMod(d) {
			return "" // of a module nested in this one
		}
	}

	return dir
}

// files returns the .go files of dir that are not tests, parsed as far as
// mode asks, or further.
func (s *ImportScope) files(dir string, mode parser.Mode) iter.Seq[*SourceFile] {
	return func(yield func(*SourceFile) bool) {
		for f := range s.parsed(dir, mode, func(name string) bool { return !strings.HasSuffix(name, "_test.go") }) {
			ignored := strings.HasPrefix(f.Name, "_") || strings.HasPrefix(f.Name, ".")
			if !ignored && f.namesPackage() && !yield(f) {
				return
			}
		}
	}
}

// parsed returns the .go files of dir whose names are wanted: those loaded, or
// else read one at a time.
func (s *ImportScope) parsed(dir string, mode parser.Mode, wanted func(name string) bool) iter.Seq[*SourceFile] {
	return func(yield func(*SourceFile) bool) {
		loaded := s.dirs.Loaded(dir)
		if loaded != nil {
			for _, f := range loaded {
				if f.AST != nil && wanted(f.Name) && !yield(f) {
					return
				}
			}

			return
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			return // a package that is not there declares nothing
		}

		fset := token.NewFileSet()

		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || !wanted(e.Name()) {
				continue
			}

			f := &SourceFile{Dir: dir, Name: e.Name(), Path: filepath.Join(dir, e.Name())}

			f.Content, f.Err = s.dirs.Overlay.ReadFile(f.Path)
			if f.Err != nil {
				continue
			}

			f.AST, f.Err = parser.ParseFile(fset, f.Path, f.Content, mode|parser.SkipObjectResolution)
			if f.AST != nil && !yield(f) {
				return
			}
		}
	}
}

// DeclaredNames returns the names that the package at importPath goes by, in
// any build configuration: none when there is no such package to read.
func (s *ImportScope) DeclaredNames(importPath string) []string {
	names, ok := s.named[importPath]
	if ok {
		return names
	}

	names = s.declaredNames(s.dirOf(importPath))

	if s.named == nil {
		s.named = make(map[string][]string)
	}

	s.named[importPath] = names

	return names
}

func (s *ImportScope) declaredNames(dir string) []string {
	if dir == "" {
		return nil
	}

	fixed := strings.HasPrefix(dir, s.dirs.ModCache+string(filepath.Separator)) ||
		strings.HasPrefix(dir, s.dirs.GoRoot+string(filepath.Separator))

	s.index.mu.Lock()
	defer s.index.mu.Unlock()

	names, ok := s.index.declared[dir]
	if ok {
		return names
	}

	for f := range s.files(dir, parser.PackageClauseOnly) {
		if !slices.Contains(names, f.AST.Name.Name) {
			names = append(names, f.AST.Name.Name)
		}
	}

	if fixed && len(names) > 0 {
		if s.index.declared == nil {
			s.index.declared = make(map[string][]string)
		}

		s.index.declared[dir] = names
	}

	return names
}

// Named returns the packages called name that the directory can import, those
// of the preferred rank first and by path within one.
func (s *ImportScope) Named(name string) ([]Importable, error) {
	var out []Importable

	seen := make(map[string]bool)

	for _, root := range s.roots {
		listing, err := s.listing(root)
		if err != nil {
			return nil, fmt.Errorf("packages of %s: %w", root.dir, err)
		}

		for _, p := range listing[name] {
			// A path that leads elsewhere is another module's.
			if seen[p.Path] || !s.visible(p.Path) || s.dirOf(p.Path) != p.dir || root.path == "" && s.tooNew(p.Path) {
				continue
			}

			seen[p.Path] = true
			p.Rank = root.rank
			out = append(out, p)
		}
	}

	slices.SortFunc(out, func(a, b Importable) int {
		if a.Rank != b.Rank {
			return int(a.Rank - b.Rank)
		}

		return strings.Compare(a.Path, b.Path)
	})

	return out, nil
}

// tooNew reports whether the module's Go version lacks the standard package.
func (s *ImportScope) tooNew(importPath string) bool {
	since, ok := addedIn[importPath]
	return ok && s.goLine != "" && version.Compare(s.goLine, since) < 0
}

// visible reports whether the rule on internal directories lets importPath be
// imported.
func (s *ImportScope) visible(importPath string) bool {
	elements := strings.Split(importPath, "/")

	i := slices.Index(elements, "internal")
	if i < 0 {
		return true
	}

	parent := strings.Join(elements[:i], "/")

	return parent != "" && (s.self == parent || strings.HasPrefix(s.self, parent+"/"))
}

// listing returns the packages of root by their name.
func (s *ImportScope) listing(root moduleRoot) (map[string][]Importable, error) {
	key := root.dir + "\x00" + root.path + "\x00" + s.config.Key()

	known, ok := s.listed[key]
	if ok {
		return known, nil
	}

	s.index.mu.Lock()
	defer s.index.mu.Unlock()

	known, ok = s.index.listings[key]
	if ok {
		return known, nil
	}

	out := make(map[string][]Importable)

	_, err := os.Stat(root.dir)
	if root.dir == "" || errors.Is(err, fs.ErrNotExist) {
		return out, nil // not downloaded
	}

	standard := root.path == ""

	var found []Importable

	err = WalkTree(root.dir, func(dir string, d fs.DirEntry, err error) error {
		switch {
		case unreadable(root.dir, dir, err):
			return filepath.SkipDir
		case err != nil:
			return err
		case !d.IsDir():
			return nil
		case InSkippedDir(root.dir, dir) || dir != root.dir && HasGoMod(dir):
			return filepath.SkipDir
		}

		rel, err := filepath.Rel(root.dir, dir)
		if err != nil {
			return err
		}

		if standard && (rel == "cmd" || rel == "builtin" || d.Name() == "internal") {
			return filepath.SkipDir
		}

		if standard && rel == "." {
			return nil
		}

		found = append(found, Importable{Path: path.Join(root.path, filepath.ToSlash(rel)), dir: dir, fixed: root.fixed})

		return nil
	})
	if err != nil {
		return nil, err
	}

	for i, name := range s.namesIn(found) {
		if name != "" && name != "main" {
			out[name] = append(out[name], found[i])
		}
	}

	if !root.fixed {
		if s.listed == nil {
			s.listed = make(map[string]map[string][]Importable)
		}

		s.listed[key] = out
	}

	if root.fixed {
		if s.index.listings == nil {
			s.index.listings = make(map[string]map[string][]Importable)
		}

		s.index.listings[key] = out
	}

	return out, nil
}

// namesIn is nameIn of each of the packages, read at the same time: the first
// listing of the standard library and large modules is what a save waits for.
func (s *ImportScope) namesIn(packages []Importable) []string {
	names := make([]string, len(packages))
	next := make(chan int, len(packages))

	for i := range packages {
		next <- i
	}

	close(next)

	var wg sync.WaitGroup
	for range workerCount(len(packages)) {
		wg.Go(func() {
			for i := range next {
				names[i] = s.nameIn(packages[i].dir)
			}
		})
	}

	wg.Wait()

	return names
}

// nameIn returns the name of the package that the configuration builds in dir.
func (s *ImportScope) nameIn(dir string) string {
	for f := range s.files(dir, parser.ImportsOnly) {
		if s.config.MatchesFile(f) {
			return f.AST.Name.Name
		}
	}

	return ""
}

// Exports returns the exported names that p declares in the configuration.
func (s *ImportScope) Exports(p Importable) map[string]bool {
	key := p.dir + "\x00" + s.config.Key()

	s.index.mu.Lock()
	defer s.index.mu.Unlock()

	known, ok := s.index.exports[key]
	if ok {
		return known
	}

	out := make(map[string]bool)

	for f := range s.files(p.dir, 0) {
		if s.config.MatchesFile(f) {
			maps.Insert(out, maps.All(declaredAtTop(f.AST, ast.IsExported)))
		}
	}

	if p.fixed {
		if s.index.exports == nil {
			s.index.exports = make(map[string]map[string]bool)
		}

		s.index.exports[key] = out
	}

	return out
}

// Imports reports whether p is, or leads through its imports to, the package
// of the directory: the directory's cannot import it.
func (s *ImportScope) Imports(p Importable) bool {
	seen := make(map[string]bool)

	var leads func(importPath, dir string) bool

	leads = func(importPath, dir string) bool {
		if importPath == s.self {
			return true
		}

		if seen[importPath] || dir == "" {
			return false
		}

		seen[importPath] = true

		for f := range s.files(dir, parser.ImportsOnly) {
			for _, spec := range f.AST.Imports {
				next := strings.Trim(spec.Path.Value, "`\"")
				// Only what is in the workspace can lead back to it.
				if s.inWorkspace(next) && leads(next, s.dirOf(next)) {
					return true
				}
			}
		}

		return false
	}

	return s.self != "" && leads(p.Path, p.dir)
}

func (s *ImportScope) inWorkspace(importPath string) bool {
	return slices.ContainsFunc(s.roots, func(r moduleRoot) bool {
		return r.rank == FromWorkspace && (importPath == r.path || strings.HasPrefix(importPath, r.path+"/"))
	})
}

// DeclaredIn returns the names declared at package level in the files of the
// directory whose package clause is name, tests included.
func (s *ImportScope) DeclaredIn(dir, name string) map[string]bool {
	out := make(map[string]bool)

	for f := range s.parsed(dir, 0, func(string) bool { return true }) {
		if f.namesPackage() && f.AST.Name.Name == name {
			maps.Insert(out, maps.All(declaredAtTop(f.AST, func(string) bool { return true })))
		}
	}

	return out
}

// ModuleDirs returns the directories of the module of the scope, none without
// a go.mod.
func (s *ImportScope) ModuleDirs() ([]string, error) {
	if s.self == "" {
		return nil, nil
	}

	root := s.roots[0].dir

	var out []string

	err := WalkTree(root, func(dir string, d fs.DirEntry, err error) error {
		switch {
		case unreadable(root, dir, err):
			return filepath.SkipDir
		case err != nil:
			return err
		case !d.IsDir():
			return nil
		case InSkippedDir(root, dir) || dir != root && HasGoMod(dir):
			return filepath.SkipDir
		}

		out = append(out, dir)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("module directories: %w", err)
	}

	return out, nil
}

// ImportedAs returns the paths that the .go files of dirs, but for the one at
// but, import under name, in every build configuration and tests included.
// Those the directory of the scope may not import are left out.
func (s *ImportScope) ImportedAs(name string, dirs []string, but string) []string {
	var out []string

	for _, dir := range dirs {
		for f := range s.parsed(dir, parser.ImportsOnly, func(string) bool { return true }) {
			if f.Path == but {
				continue
			}

			for _, spec := range f.AST.Imports {
				importPath := strings.Trim(spec.Path.Value, "`\"")
				if importPath == "C" || slices.Contains(out, importPath) || !s.visible(importPath) {
					continue
				}

				if s.importedAs(spec, importPath, name) {
					out = append(out, importPath)
				}
			}
		}
	}

	return out
}

func (s *ImportScope) importedAs(spec *ast.ImportSpec, importPath, name string) bool {
	if spec.Name != nil {
		return spec.Name.Name == name
	}

	names := s.DeclaredNames(importPath)
	if len(names) == 0 {
		return AssumedName(importPath) == name
	}

	return slices.Contains(names, name)
}

// Lookup returns the package at importPath, false when it cannot be read.
func (s *ImportScope) Lookup(importPath string) (Importable, bool) {
	return Importable{Path: importPath, dir: s.dirOf(importPath)}, len(s.DeclaredNames(importPath)) > 0
}

// Blocked reports whether a requirement that is not downloaded ranks above
// rank: what is meant may be one of its packages.
func (s *ImportScope) Blocked(rank ImportRank) bool { return rank > s.missing }

// AssumedName is the name a reader takes the package at importPath to have,
// when its import gives none.
func AssumedName(importPath string) string {
	base := path.Base(importPath)

	major, ok := strings.CutPrefix(base, "v")
	if ok && path.Dir(importPath) != "." {
		_, err := strconv.Atoi(major)
		if err == nil {
			base = path.Base(path.Dir(importPath))
		}
	}

	base = strings.TrimPrefix(base, "go-")

	end := strings.IndexFunc(base, func(r rune) bool { return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if end >= 0 {
		base = base[:end]
	}

	return base
}

// declaredAtTop returns the wanted names that file declares at package level.
func declaredAtTop(file *ast.File, wanted func(string) bool) map[string]bool {
	out := make(map[string]bool)

	add := func(id *ast.Ident) {
		if wanted(id.Name) {
			out[id.Name] = true
		}
	}

	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			if decl.Recv == nil {
				add(decl.Name)
			}
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					add(spec.Name)
				case *ast.ValueSpec:
					for _, name := range spec.Names {
						add(name)
					}
				}
			}
		}
	}

	return out
}
