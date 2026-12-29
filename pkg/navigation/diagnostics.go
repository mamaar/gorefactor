package navigation

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/scanner"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	goanalysis "golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/all"
	modulerules "github.com/mamaar/gorefactor/pkg/analyzers/module"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
	"github.com/mamaar/gorefactor/pkg/types"
)

// Severity is how much a diagnostic matters, numbered as in the protocol.
type Severity int

const (
	SeverityError   Severity = 1
	SeverityWarning Severity = 2
	SeverityHint    Severity = 4
)

// The sources of compiler errors. A finding's source is its analyzer's name.
const (
	SourceSyntax   = "syntax"
	SourceCompiler = "compiler"
)

// Diagnostic is what is wrong at a place.
type Diagnostic struct {
	Location
	Severity    Severity
	Source      string
	Message     string
	Unnecessary bool      // the code there can go
	Related     []Related // other places it is about
}

// Related is a place a diagnostic is about besides its own, and what it is there.
type Related struct {
	Location
	Message string
}

// PackageAnalyzers and ModuleAnalyzers are go vet's passes and gorefactor's own,
// those that judge by a package and those that judge by the module. Passes that
// use facts are left out: without those of dependencies they report what is not
// there.
var PackageAnalyzers, ModuleAnalyzers = func() (perPackage, moduleWide []*goanalysis.Analyzer) {
	for _, a := range slices.Concat(all.Standard, all.Analyzers) {
		switch {
		case analyzers.UsesFacts(a):
		case slices.Contains(a.Requires, modulerules.Analyzer):
			moduleWide = append(moduleWide, a)
		default:
			perPackage = append(perPackage, a)
		}
	}

	return perPackage, moduleWide
}()

// InModule reports whether dir belongs to the module at root, rather than to one
// nested below it, whose requirements a workspace at root does not have.
func InModule(root, dir string) bool {
	return analysis.GoModFile(dir) == filepath.Join(root, "go.mod")
}

// CompileErrors returns why the package at dir of v does not compile: its
// syntax errors, or else its type errors. A package that imports one with syntax
// errors is not checked, as the compiler does not.
func CompileErrors(ctx context.Context, v *analysis.View, dir string) ([]Diagnostic, error) {
	found := syntaxErrors(v, dir, true)
	if len(found) > 0 {
		return found, nil
	}

	broken, err := importsBroken(v, dir)
	if err != nil || broken {
		return nil, err
	}

	pkg := v.Workspace.Packages[dir]
	if pkg == nil {
		return nil, ctx.Err()
	}

	graph, err := imports(v)
	if err != nil {
		return nil, err
	}

	err = v.Parser.EnsureTypeCheckedAlong(ctx, v.Workspace, graph.union, []string{dir})
	if err != nil {
		return nil, err
	}

	fset := v.Workspace.FileSet
	ends := exprEnds{}

	place := func(pos token.Pos) Location {
		at := fset.PositionFor(pos, false)
		return Location{Path: at.Filename, Offset: at.Offset, End: ends.at(fset, fileOf(pkg, at.Filename), pos)}
	}
	last := -1 // of found, what an error that continues one belongs to

	for _, e := range pkg.Errors {
		more, continues := strings.CutPrefix(e.Msg, "\t")
		if continues {
			if last >= 0 && e.Pos.IsValid() {
				found[last].Related = append(found[last].Related, Related{place(e.Pos), more})
			}

			continue
		}

		if !e.Pos.IsValid() {
			last = -1
			continue
		}

		last = len(found)
		d := Diagnostic{
			Location: place(e.Pos),
			Severity: SeverityError,
			Source:   SourceCompiler,
			Message:  e.Msg,
		}
		// go/types keeps its error codes to itself.
		d.Unnecessary = strings.HasPrefix(e.Msg, "declared and not used") ||
			strings.HasSuffix(e.Msg, " and not used") && strings.Contains(e.Msg, " imported ")
		found = append(found, d)
	}

	sortDiagnostics(found)

	return found, nil
}

// syntaxErrors returns those of the files of dir that v builds, test files
// included only with tests.
func syntaxErrors(v *analysis.View, dir string, tests bool) []Diagnostic {
	var found []Diagnostic

	for _, f := range v.Sources().Dir(dir) {
		if f.Err == nil || !tests && strings.HasSuffix(f.Name, "_test.go") || !v.Config.MatchesFile(f) {
			continue
		}

		list, ok := errors.AsType[scanner.ErrorList](f.Err)
		if !ok {
			continue // the file could not be read
		}

		// One per line, as the compiler has it: the rest mostly follow from the first.
		list = slices.Clone(list)
		list.RemoveMultiples()

		for _, e := range list {
			offset := min(e.Pos.Offset, len(f.Content))
			found = append(found, Diagnostic{
				Path: f.Path, Offset: offset, End: min(offset+1, len(f.Content)),
				Severity: SeverityError,
				Source:   SourceSyntax,
				Message:  e.Msg,
			})
		}
	}

	return found
}

// importGraph is the import graph of a view, built once until its sources change.
type importGraph struct {
	production, union map[string][]string
}

func imports(v *analysis.View) (importGraph, error) {
	built, err := v.Derived("navigation.imports", func() (any, error) {
		g := analysis.ImportGraph(v.Workspace)
		return importGraph{g.Production, g.Union()}, nil
	})
	if err != nil {
		return importGraph{}, fmt.Errorf("import graph: %w", err)
	}

	return built.(importGraph), nil //nolint:forcetypeassert // only the above uses the key
}

// importsBroken reports whether the package at dir imports, directly or not,
// one with syntax errors.
func importsBroken(v *analysis.View, dir string) (bool, error) {
	graph, err := imports(v)
	if err != nil {
		return false, err
	}

	seen := map[string]bool{dir: true}

	var broken func(dir string) bool

	broken = func(dir string) bool {
		return slices.ContainsFunc(graph.production[dir], func(dep string) bool {
			if seen[dep] {
				return false
			}

			seen[dep] = true

			return len(syntaxErrors(v, dep, false)) > 0 || broken(dep)
		})
	}

	return broken(dir), nil
}

func fileOf(pkg *types.Package, path string) *ast.File {
	name := filepath.Base(path)

	for _, files := range []map[string]*types.File{pkg.Files, pkg.TestFiles} {
		f := files[name]
		if f != nil {
			return f.AST
		}
	}

	return nil
}

// exprEnds holds, for each file asked about, where the largest expression that
// starts at a position ends. A file is walked once, however much is reported.
type exprEnds map[*ast.File]map[token.Pos]token.Pos

// at returns the offset at which what starts at pos in file ends: the largest
// expression there, or else one byte on.
func (ends exprEnds) at(fset *token.FileSet, file *ast.File, pos token.Pos) int {
	offset := fset.PositionFor(pos, false).Offset
	if file == nil {
		return offset
	}

	of := ends[file]
	if of == nil {
		of = make(map[token.Pos]token.Pos)
		ends[file] = of

		ast.Inspect(file, func(n ast.Node) bool {
			if e, ok := n.(ast.Expr); ok {
				of[e.Pos()] = max(of[e.Pos()], e.End())
			}

			return true
		})
	}

	end := of[pos]
	if !end.IsValid() {
		return min(offset+1, fset.File(pos).Size())
	}

	return fset.PositionFor(end, false).Offset
}

// Analysis is what analyzers report in a package, with the fixes they suggest.
// It holds until the next change.
type Analysis struct {
	Diagnostics []Diagnostic

	view    *analysis.View
	reports []reported // one for each of Diagnostics
}

type reported struct {
	analyzer string
	found    goanalysis.Diagnostic
}

// Findings returns what the analyzers of list report in the package at dir of
// v, as Analyze does.
func Findings(
	ctx context.Context, v *analysis.View, dir string, list []*goanalysis.Analyzer, opts ...analyzers.Option,
) ([]Diagnostic, error) {
	a, err := Analyze(ctx, v, dir, list, opts...)
	if a == nil {
		return nil, err
	}

	return a.Diagnostics, err
}

// Analyze runs the analyzers of list on the package at dir of v. A package with
// syntax errors, or that imports one, is left alone. ctx is looked at before
// each analyzer. What the others find is returned with the joined errors of
// those that fail.
func Analyze(
	ctx context.Context, v *analysis.View, dir string, list []*goanalysis.Analyzer, opts ...analyzers.Option,
) (*Analysis, error) {
	pkg := v.Workspace.Packages[dir]
	if pkg == nil || len(syntaxErrors(v, dir, true)) > 0 {
		return &Analysis{view: v}, ctx.Err()
	}

	broken, err := importsBroken(v, dir)
	if err != nil {
		return nil, err
	}

	if broken {
		return &Analysis{view: v}, ctx.Err()
	}

	err = v.Parser.EnsureTypeCheckedInOrder(ctx, v.Workspace, []string{dir})
	if err != nil {
		return nil, err
	}

	type finding struct {
		Diagnostic
		reported
	}

	var (
		found    []finding
		failures []error
	)

	fset := v.Workspace.FileSet
	ends := exprEnds{}

	opts = append([]analyzers.Option{analyzers.WithShared(analyzers.NewShared())}, opts...)

	for _, a := range list {
		err := ctx.Err()
		if err != nil {
			return nil, err
		}

		result, err := analyzers.Run(v.Workspace, a, dir, opts...)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", a.Name, err))
			continue
		}

		severity := SeverityHint
		if suppress.GroupOf(a) != "" {
			severity = SeverityWarning
		}

		place := func(pos, end token.Pos) Location {
			at := fset.PositionFor(pos, false)

			l := Location{Path: at.Filename, Offset: at.Offset}
			if end.IsValid() {
				l.End = fset.PositionFor(end, false).Offset
			} else {
				l.End = ends.at(fset, fileOf(pkg, at.Filename), pos)
			}

			return l
		}

		for _, d := range result.Diagnostics {
			one := Diagnostic{Location: place(d.Pos, d.End), Severity: severity, Source: a.Name, Message: d.Message}

			for _, r := range d.Related {
				if r.Pos.IsValid() {
					one.Related = append(one.Related, Related{place(r.Pos, r.End), r.Message})
				}
			}

			found = append(found, finding{one, reported{a.Name, d}})
		}
	}

	slices.SortStableFunc(found, func(a, b finding) int { return compareDiagnostics(a.Diagnostic, b.Diagnostic) })

	out := &Analysis{view: v}

	for _, f := range found {
		out.Diagnostics = append(out.Diagnostics, f.Diagnostic)
		out.reports = append(out.reports, f.reported)
	}

	return out, errors.Join(failures...)
}

func sortDiagnostics(found []Diagnostic) {
	slices.SortStableFunc(found, compareDiagnostics)
}

func compareDiagnostics(a, b Diagnostic) int {
	return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(a.Offset, b.Offset))
}

// Package is the package of a file, as the build configuration that includes
// the file sees it. It holds until the next change.
type Package struct {
	View *analysis.View
	Dir  string
}

// PackageDirs returns the directories that hold the packages of the modules,
// those of the module cache and the standard library left out.
func (s *Snapshot) PackageDirs() ([]string, error) {
	var out []string

	for _, m := range s.n.modules {
		for _, dir := range m.set.Sources().Dirs() {
			_, ok, err := s.PackageIn(dir)
			if err != nil {
				return nil, err
			}

			if ok && s.n.moduleOfDir(dir) == m {
				out = append(out, dir)
			}
		}
	}

	return out, nil
}

// PackageIn returns the package at dir as the default build configuration sees
// it, or false if no module holds Go files there, or dir is in the module cache
// or the standard library.
func (s *Snapshot) PackageIn(dir string) (Package, bool, error) {
	m := s.n.moduleOfDir(dir)
	if m == nil || len(m.set.Sources().Dir(dir)) == 0 {
		return Package{}, false, nil
	}

	goroot, modcache, err := s.n.goDirs()
	if err != nil {
		return Package{}, false, err
	}

	if within(modcache, dir) || within(goroot, dir) {
		return Package{}, false, nil
	}

	return Package{m.set.Primary(), dir}, true, nil
}

// ImportOrder returns dirs with every package after those of dirs that it
// imports, directly or not, so that checking them in turn checks one at a time.
func (s *Snapshot) ImportOrder(dirs []string) ([]string, error) {
	wanted := make(map[string]bool, len(dirs))
	for _, dir := range dirs {
		wanted[dir] = true
	}

	var (
		out     []string
		failure error
		visit   func(dir string)
	)

	seen := make(map[string]bool)
	visit = func(dir string) {
		if seen[dir] {
			return
		}

		seen[dir] = true

		if m := s.n.moduleOfDir(dir); m != nil {
			graph, err := imports(m.set.Primary())
			failure = cmp.Or(failure, err)

			for _, dep := range graph.union[dir] {
				visit(dep)
			}
		}

		if wanted[dir] {
			out = append(out, dir)
		}
	}

	for _, dir := range slices.Sorted(slices.Values(dirs)) {
		visit(dir)
	}

	return out, failure
}

// Text returns the text of the file at path that was checked, or that of a file
// no module holds as it reads now.
func (s *Snapshot) Text(path string) ([]byte, error) {
	if m := s.n.moduleOf(path); m != nil {
		if f := m.set.Sources().File(path); f != nil {
			return f.Content, nil
		}
	}

	return s.ReadFile(path)
}

// PackageOf returns the package of the .go file at path, or false if no module
// builds it.
func (s *Snapshot) PackageOf(path string) (Package, bool, error) {
	m := s.n.moduleOf(path)
	if m == nil {
		return Package{}, false, nil
	}

	dir, name := filepath.Dir(path), filepath.Base(path)
	holds := func(v *analysis.View) bool {
		pkg := v.Workspace.Packages[dir]
		return pkg != nil && (pkg.Files[name] != nil || pkg.TestFiles[name] != nil)
	}

	primary := m.set.Primary()
	if holds(primary) {
		return Package{primary, dir}, true, nil
	}

	views, err := m.set.Views()
	if err != nil {
		return Package{}, false, err
	}

	i := slices.IndexFunc(views, holds)
	if i >= 0 {
		return Package{views[i], dir}, true, nil
	}

	// A file whose package clause does not parse is in no package.
	f := m.set.Sources().File(path)
	if f != nil && f.Err != nil && primary.Config.MatchesFile(f) {
		return Package{primary, dir}, true, nil
	}

	return Package{}, false, nil
}

// Affected returns the directories of the packages in which a change of the
// files in the directories of changed can alter what is found: those, every
// package of a module that imports one of them, directly or not, and those
// whose test files import one of these.
//
// It goes by the imports written in the files, those of every build
// configuration and of external tests, which name a package that is gone or
// does not parse as well, and which a module just loaded has not resolved yet.
func (s *Snapshot) Affected(changed []string) map[string]bool {
	imported, replaced := s.n.imports(), s.n.replacements()
	affected := make(map[string]bool)
	followed := make(map[string]bool)

	for work := slices.Clone(changed); len(work) > 0; work = work[1:] {
		dir := work[0]
		affected[dir] = true

		paths := []string{importPath(dir)}

		for r := range replaced {
			if within(r.dir, dir) {
				paths = append(paths, path.Join(r.path, strings.TrimPrefix(filepath.ToSlash(dir[len(r.dir):]), "/")))
			}
		}

		for _, p := range paths {
			// Nothing imports a test file, so it passes the change no further.
			for _, importer := range imported.byTests[p] {
				affected[importer] = true
			}

			for _, importer := range imported.byCode[p] {
				if !followed[importer] {
					followed[importer] = true
					affected[importer] = true
					work = append(work, importer)
				}
			}
		}
	}

	return affected
}

// importers holds, by import path, the directories of the modules' files that
// import it, test files apart.
type importers struct{ byCode, byTests map[string][]string }

func (n *Navigator) imports() importers {
	out := importers{make(map[string][]string), make(map[string][]string)}

	for _, m := range n.modules {
		tree := m.set.Sources()
		for _, dir := range tree.Dirs() {
			for _, f := range tree.Dir(dir) {
				if f.AST == nil {
					continue
				}

				by := out.byCode
				if strings.HasSuffix(f.Name, "_test.go") {
					by = out.byTests
				}

				for _, spec := range f.AST.Imports {
					path := strings.Trim(spec.Path.Value, "`\"")
					by[path] = append(by[path], dir)
				}
			}
		}
	}

	return out
}

// importPath returns what the module around dir calls the package there, or ""
// without one. dir may be gone.
func importPath(dir string) string {
	mod := analysis.GoModFile(dir)
	if mod == "" {
		return ""
	}

	content, err := os.ReadFile(mod)
	if err != nil {
		return ""
	}

	rel, err := filepath.Rel(filepath.Dir(mod), dir)
	if err != nil {
		return ""
	}

	return path.Join(modfile.ModulePath(content), filepath.ToSlash(rel))
}

// replacement is a folder that stands for the module at path.
type replacement struct{ path, dir string }

// replacements returns the folders the modules' go.mod and go.work files put in
// the place of other modules, whose own go.mod may call them something else.
func (n *Navigator) replacements() map[replacement]bool {
	out := make(map[replacement]bool)

	add := func(file string, replaces []*modfile.Replace) {
		for _, r := range replaces {
			if r.New.Version != "" {
				continue // a module, not a folder
			}

			dir := filepath.FromSlash(r.New.Path)
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(filepath.Dir(file), dir)
			}

			out[replacement{r.Old.Path, filepath.Clean(dir)}] = true
		}
	}

	// The go tool reports a file that cannot be read or parsed.
	for _, m := range n.modules {
		file := filepath.Join(m.dir, "go.mod")

		content, err := os.ReadFile(file)
		if err == nil {
			parsed, err := modfile.Parse(file, content, nil)
			if err == nil {
				add(file, parsed.Replace)
			}
		}

		file = analysis.GoWorkFile(m.dir)

		content, err = os.ReadFile(file)
		if err == nil {
			parsed, err := modfile.ParseWork(file, content, nil)
			if err == nil {
				add(file, parsed.Replace)
			}
		}
	}

	return out
}
