package analyzers

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/types/objectpath"

	wsanalysis "github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/analyzers/module"
	wstypes "github.com/mamaar/gorefactor/pkg/types"
)

// RunResult holds the output of running an analyzer across one or more packages.
type RunResult struct {
	Result      any
	Diagnostics []analysis.Diagnostic
	// Skipped lists the import paths of packages left unanalyzed because they
	// have type errors, or import "C", and the analyzer does not set
	// RunDespiteErrors, and the test files of analyzed packages it left out for
	// type errors, as "import/path (file_test.go)".
	Skipped []string
}

// Option configures Run.
type Option func(*runState)

// WithModule gives the analyzers that look beyond one package the module ws
// belongs to.
func WithModule(m *module.Module) Option {
	return func(rs *runState) { rs.module = m }
}

// WithCgoPackages runs an analyzer on packages that import "C" though it does
// not run despite errors. What C declares has no type there, which can panic it.
func WithCgoPackages() Option {
	return func(rs *runState) { rs.cgoPackages = true }
}

// Shared holds what runs over the same unchanged workspace have in common: the
// results and facts of the analyzers that others require.
type Shared struct {
	// facts holds object facts exported so far, so a package sees the facts
	// of the workspace packages it imports.
	facts map[factKey]analysis.Fact
	// results caches required analyzers' results, one computation per unit.
	results map[resultKey]any
}

// NewShared returns an empty Shared.
func NewShared() *Shared {
	return &Shared{facts: make(map[factKey]analysis.Fact), results: make(map[resultKey]any)}
}

// WithShared lets a run reuse and extend s. Runs that share must not overlap,
// and s keeps every syntax tree index alive: use one per batch of runs.
func WithShared(s *Shared) Option {
	return func(rs *runState) { rs.Shared = s }
}

// Run executes an analyzer against workspace packages and returns its typed result
// plus any diagnostics reported. If pkgFilter is non-empty, only the matching
// package is reported on, and it is an error if there is none; otherwise all
// packages are. An analyzer that uses facts also runs, unreported, on the
// workspace packages the filtered package imports, so their facts exist. An
// analyzer that requires module.Analyzer also needs WithModule. A package the
// analyzer fails or panics on does not stop the others: their result is returned
// with the joined errors.
func Run(ws *wstypes.Workspace, a *analysis.Analyzer, pkgFilter string, opts ...Option) (*RunResult, error) {
	var packages []*wstypes.Package

	if pkgFilter != "" {
		resolved := wstypes.ResolvePackagePath(ws, pkgFilter)

		pkg, ok := ws.Packages[resolved]
		if !ok {
			return nil, fmt.Errorf("package %q is not in the workspace, or has no files in its default build configuration", pkgFilter)
		}

		packages = []*wstypes.Package{pkg}
	} else {
		for _, pkg := range ws.Packages {
			packages = append(packages, pkg)
		}

		sort.Slice(packages, func(i, j int) bool {
			return packages[i].ImportPath < packages[j].ImportPath
		})
	}

	rs := &runState{ws: ws, Shared: NewShared()}
	for _, opt := range opts {
		opt(rs)
	}

	combined := &RunResult{}

	var failures []error

	for _, pkg := range dependenciesFirst(ws, packages, pkgFilter != "" && UsesFacts(a)) {
		reported := slices.Contains(packages, pkg)

		rr, err := rs.runPackage(a, pkg)
		if err != nil {
			failures = append(failures, fmt.Errorf("run: %w", err))
			continue
		}

		if !reported {
			continue
		}

		combined.Diagnostics = append(combined.Diagnostics, rr.Diagnostics...)
		combined.Skipped = append(combined.Skipped, rr.Skipped...)
		combined.Result = mergeResults(combined.Result, rr.Result)
	}

	return combined, errors.Join(failures...)
}

// UsesFacts reports whether a or an analyzer it requires exchanges facts. Run
// has those of workspace packages only, not of the standard library and other
// dependencies.
func UsesFacts(a *analysis.Analyzer) bool {
	return len(a.FactTypes) > 0 || slices.ContainsFunc(a.Requires, UsesFacts)
}

// mergeResults accumulates per-package analyzer results into a single value.
//
// Callers of Run type-assert the returned RunResult.Result to the analyzer's
// own concrete slice type (e.g. rr.Result.([]*ifinit.Result)), so we cannot
// simply collect results into a []any — that would break every existing
// assertion. Instead we use reflection to append same-typed slices together,
// preserving the concrete element type across the merge. Non-slice results
// (or slices of mismatched types, which should not occur in practice) fall
// back to last-write-wins, matching the pre-existing behaviour.
func mergeResults(acc, next any) any {
	if acc == nil {
		return next
	}

	if next == nil {
		return acc
	}

	accVal := reflect.ValueOf(acc)

	nextVal := reflect.ValueOf(next)
	if accVal.Kind() == reflect.Slice && nextVal.Kind() == reflect.Slice &&
		reflect.TypeOf(acc) == reflect.TypeOf(next) {
		return reflect.AppendSlice(accVal, nextVal).Interface()
	}

	return next
}

// runState is the state shared by the packages of one Run call.
type runState struct {
	*Shared

	ws          *wstypes.Workspace
	module      *module.Module
	cgoPackages bool
}

// factKey names a fact. Objects reachable by an object path are keyed by it,
// so the several go/types copies of one package (the type checker hands out a
// production-only view while a test import cycle is in progress) share facts.
type factKey struct {
	analyzer *analysis.Analyzer
	typ      reflect.Type
	pkg      string
	path     objectpath.Path
	obj      types.Object
}

func newFactKey(a *analysis.Analyzer, obj types.Object, fact analysis.Fact, external *types.Package) factKey {
	key := factKey{analyzer: a, typ: reflect.TypeOf(fact)}

	// Nothing imports an external test package, and its objects would share
	// paths with the package under test. Without a go.mod import paths are empty
	// and packages do not import each other.
	if obj.Pkg() != nil && obj.Pkg() != external && obj.Pkg().Path() != "" {
		path, err := objectpath.For(obj)
		if err == nil {
			key.pkg, key.path = obj.Pkg().Path(), path
			return key
		}
	}

	key.obj = obj

	return key
}

// resultKey names a result by what the pass covered. Import paths do not: they
// are empty without a go.mod, and that of external tests can be a package's own.
type resultKey struct {
	of       *wstypes.Package
	external bool
	files    int // an analyzer that runs despite errors sees more of a unit's files
	analyzer *analysis.Analyzer
}

// unit is what one pass covers: a package's own files, or the files of its
// external test package, each with its own type information.
type unit struct {
	of       *wstypes.Package
	name     string
	files    []*wstypes.File
	pkg      *types.Package
	info     *types.Info
	external bool
	// ignored and other are what pass.IgnoredFiles and pass.OtherFiles list. As
	// in the go tool, the external test unit has none.
	ignored []string
	other   []string
}

// unitsOf splits pkg into its units. Test files that were dropped from
// type-checking are left out, unless a runs despite errors and takes them with
// the partial type information they have. failed reports whether pkg's own check failed, in which
// case its analyzer-visible information is incomplete; externalFailed reports
// external test files whose check failed, leaving them no type information.
func unitsOf(pkg *wstypes.Package, a *analysis.Analyzer) (units []*unit, failed, externalFailed bool) {
	typesPkg := pkg.TypesPkg
	if typesPkg == nil {
		typesPkg = types.NewPackage(pkg.ImportPath, pkg.Name)
	}

	typesInfo := pkg.TypesInfo
	if typesInfo == nil {
		typesInfo = &types.Info{}
	}

	own := &unit{of: pkg, name: pkg.ImportPath, pkg: typesPkg, info: typesInfo}
	ext := &unit{of: pkg, name: pkg.ImportPath + "_test", pkg: pkg.ExternalTestTypesPkg, info: pkg.ExternalTestTypesInfo, external: true}

	for _, name := range slices.Sorted(maps.Keys(pkg.Files)) {
		own.files = append(own.files, pkg.Files[name])
	}

	for _, name := range slices.Sorted(maps.Keys(pkg.TestFiles)) {
		f := pkg.TestFiles[name]

		switch {
		case f.AST == nil, pkg.ExcludedTestFiles[name] != nil && !a.RunDespiteErrors:
		case pkg.ExternalTestTypesPkg != nil && f.AST.Name.Name != pkg.Name:
			ext.files = append(ext.files, f)
		default:
			own.files = append(own.files, f)
		}
	}

	units = append(units, own)
	if len(ext.files) > 0 && ext.info != nil {
		units = append(units, ext)
	}

	return units, pkg.TypesChecked && pkg.TypesErr != nil, len(ext.files) > 0 && ext.info == nil
}

// dependenciesFirst orders pkgs so that a package comes after the workspace
// packages it imports; ties and import cycles keep the input order. With
// withDeps the packages pkgs import, directly or not, are included.
func dependenciesFirst(ws *wstypes.Workspace, pkgs []*wstypes.Package, withDeps bool) []*wstypes.Package {
	edges := importEdges(ws)
	selected := make(map[*wstypes.Package]bool, len(pkgs))

	for _, pkg := range pkgs {
		selected[pkg] = true
	}

	ordered := make([]*wstypes.Package, 0, len(pkgs))
	visited := make(map[string]bool, len(pkgs))

	var visit func(path string)

	visit = func(path string) {
		if visited[path] {
			return
		}

		visited[path] = true

		for _, dep := range edges[path] {
			visit(dep)
		}

		pkg := ws.Packages[path]
		if selected[pkg] || (withDeps && pkg != nil) {
			ordered = append(ordered, pkg)
		}
	}

	for _, pkg := range pkgs {
		visit(pkg.Path)
	}

	return ordered
}

// importEdges returns each package's workspace imports: the production ones,
// then the test ones that do not lead back through production imports. Facts
// flow along production imports, which cannot cycle; a test import that closes
// a cycle with them must not reorder the packages it closes it with.
func importEdges(ws *wstypes.Workspace) map[string][]string {
	graph := wsanalysis.ImportGraph(ws)
	edges := make(map[string][]string, len(graph.Production))

	var reaches func(from, to string, seen map[string]bool) bool

	reaches = func(from, to string, seen map[string]bool) bool {
		if from == to {
			return true
		}

		if seen[from] {
			return false
		}

		seen[from] = true

		return slices.ContainsFunc(graph.Production[from], func(next string) bool { return reaches(next, to, seen) })
	}

	for path, prod := range graph.Production {
		edges[path] = slices.Clone(prod)

		for _, dep := range graph.Test[path] {
			if !slices.Contains(prod, dep) && !reaches(dep, path, map[string]bool{}) {
				edges[path] = append(edges[path], dep)
			}
		}
	}

	return edges
}

// cgoSafe names the analyzers that do without the types of what C declares,
// though they do not run despite errors.
var cgoSafe = []string{
	"boolparam", "ctxbackground", "errmsgstyle", "getterprefix", "paramcount", "receivername",
	"resultcount", "singleimpliface", "singleuserfunc", "unusedexport", "unusedparam", "writeonly",
}

func importsC(pkg *wstypes.Package) bool {
	for _, f := range pkg.Files {
		if slices.ContainsFunc(f.AST.Imports, func(spec *ast.ImportSpec) bool { return spec.Path.Value == `"C"` }) {
			return true
		}
	}

	return false
}

// runPackage executes an analyzer against the units of a single workspace package.
func (rs *runState) runPackage(a *analysis.Analyzer, pkg *wstypes.Package) (*RunResult, error) {
	units, failed, externalFailed := unitsOf(pkg, a)
	// With FakeImportC what C declares has no type, and no error says so.
	cgo := !rs.cgoPackages && !slices.Contains(cgoSafe, a.Name) && importsC(pkg)
	if !a.RunDespiteErrors && (failed || cgo) {
		return &RunResult{Skipped: []string{pkg.ImportPath}}, nil
	}

	err := rs.listLeftOut(units[0])
	if err != nil {
		return nil, err
	}

	combined := &RunResult{}
	if externalFailed {
		combined.Skipped = []string{pkg.ImportPath + "_test"}
	}

	if !a.RunDespiteErrors {
		for _, name := range slices.Sorted(maps.Keys(pkg.ExcludedTestFiles)) {
			combined.Skipped = append(combined.Skipped, fmt.Sprintf("%s (%s)", pkg.ImportPath, name))
		}
	}

	for _, u := range units {
		rr, err := rs.runUnit(a, u)
		if err != nil {
			return nil, err
		}

		combined.Diagnostics = append(combined.Diagnostics, rr.Diagnostics...)
		combined.Result = mergeResults(combined.Result, rr.Result)
	}

	return combined, nil
}

// listLeftOut fills in the files of u's directory that type-checking leaves out.
func (rs *runState) listLeftOut(u *unit) error {
	for _, name := range slices.Sorted(maps.Keys(u.of.IgnoredFiles)) {
		u.ignored = append(u.ignored, u.of.IgnoredFiles[name].Path)
	}

	if rs.ws.OtherFiles == nil {
		return nil
	}

	built, ignored, err := rs.ws.OtherFiles(u.of.Dir)
	if err != nil {
		return fmt.Errorf("package %s: %w", u.name, err)
	}

	u.other = built
	u.ignored = append(u.ignored, ignored...)

	return nil
}

// runUnit runs a on u, returning a panic inside an analyzer as an error.
func (rs *runState) runUnit(a *analysis.Analyzer, u *unit) (res *RunResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			res, err = nil, fmt.Errorf("analyzer %s panicked on package %s: %v", a.Name, u.name, r)
		}
	}()

	var diags []analysis.Diagnostic

	pass, err := rs.buildPass(u, a, func(d analysis.Diagnostic) {
		diags = append(diags, d)
	})
	if err != nil {
		return nil, err
	}

	out, err := a.Run(pass)
	if err != nil {
		return nil, err
	}

	return &RunResult{Result: out, Diagnostics: diags}, nil
}

func (rs *runState) buildPass(u *unit, a *analysis.Analyzer, report func(analysis.Diagnostic)) (*analysis.Pass, error) {
	files := make([]*ast.File, 0, len(u.files))
	for _, f := range u.files {
		files = append(files, f.AST)
	}

	var external *types.Package
	if u.external {
		external = u.pkg
	}

	pass := &analysis.Pass{
		Analyzer:  a,
		Fset:      rs.ws.FileSet,
		Files:     files,
		Pkg:       u.pkg,
		TypesInfo: u.info,
		Report:    report,
		ResultOf:  make(map[*analysis.Analyzer]any),

		TypesSizes:   types.SizesFor("gc", runtime.GOARCH),
		IgnoredFiles: u.ignored,
		OtherFiles:   u.other,
		ReadFile:     u.readFile,
		ExportObjectFact: func(obj types.Object, fact analysis.Fact) {
			rs.facts[newFactKey(a, obj, fact, external)] = fact
		},
		ImportObjectFact: func(obj types.Object, fact analysis.Fact) bool {
			stored, ok := rs.facts[newFactKey(a, obj, fact, external)]
			if !ok {
				return false
			}

			reflect.ValueOf(fact).Elem().Set(reflect.ValueOf(stored).Elem())

			return true
		},
	}

	if rs.ws.Module != nil {
		pass.Module = &analysis.Module{Path: rs.ws.Module.Path}
	}

	// Pre-compute results for required analyzers.
	for _, req := range a.Requires {
		switch {
		case req.Name == "inspect":
			// One inspector per unit: typeindex rejects results built on a different one.
			key := resultKey{u.of, u.external, len(u.files), req}

			res, ok := rs.results[key]
			if !ok {
				res = inspector.New(files)
				rs.results[key] = res
			}

			pass.ResultOf[req] = res
		case req == module.Analyzer:
			if rs.module == nil {
				return nil, fmt.Errorf("analyzer %s needs the module: pass WithModule", a.Name)
			}

			pass.ResultOf[req] = rs.module
		default:
			key := resultKey{u.of, u.external, len(u.files), req}

			res, ok := rs.results[key]
			if !ok {
				reqPass, err := rs.buildPass(u, req, func(analysis.Diagnostic) {})
				if err != nil {
					return nil, err
				}

				res, err = req.Run(reqPass)
				if err != nil {
					return nil, err
				}

				rs.results[key] = res
			}

			pass.ResultOf[req] = res
		}
	}

	return pass, nil
}

// readFile returns a Go file of u as loaded, and another of its files from disk.
func (u *unit) readFile(filename string) ([]byte, error) {
	for _, f := range u.files {
		if f.Path == filename {
			return f.OriginalContent, nil
		}
	}

	if slices.Contains(u.ignored, filename) || slices.Contains(u.other, filename) {
		f := u.of.IgnoredFiles[filepath.Base(filename)]
		if f != nil {
			return f.OriginalContent, nil
		}

		return os.ReadFile(filename)
	}

	return nil, fmt.Errorf("%s is not a file of package %s", filename, u.name)
}

// EditRange returns where edit starts and ends in its file's own bytes,
// ignoring //line directives. A pure insertion may leave End unset.
func EditRange(fset *token.FileSet, edit analysis.TextEdit) (start, end token.Position) {
	start = fset.PositionFor(edit.Pos, false)
	if !edit.End.IsValid() {
		return start, start
	}

	return start, fset.PositionFor(edit.End, false)
}

// DiagnosticsToChanges converts diagnostics with SuggestedFixes into types.Change slices.
// It picks the first SuggestedFix from each diagnostic (if any).
func DiagnosticsToChanges(fset *token.FileSet, diags []analysis.Diagnostic) []wstypes.Change {
	var changes []wstypes.Change

	for _, d := range diags {
		if len(d.SuggestedFixes) == 0 {
			continue
		}

		fix := d.SuggestedFixes[0]
		for _, edit := range fix.TextEdits {
			startPos, endPos := EditRange(fset, edit)
			changes = append(changes, wstypes.Change{
				File:        startPos.Filename,
				Start:       startPos.Offset,
				End:         endPos.Offset,
				NewText:     string(edit.NewText),
				Description: fix.Message,
				Fragment:    true,
			})
		}
	}

	return changes
}

// FileContents maps each file path of the workspace's packages, test files
// included, to its content as loaded.
func FileContents(ws *wstypes.Workspace) map[string][]byte {
	contents := make(map[string][]byte)

	for _, pkg := range ws.Packages {
		for _, file := range pkg.Files {
			contents[file.Path] = file.OriginalContent
		}

		for _, file := range pkg.TestFiles {
			contents[file.Path] = file.OriginalContent
		}
	}

	return contents
}

// FillOldText populates each change's OldText from the workspace's copy of the
// file it applies to.
//
// This serves two purposes. A dry run renders OldText as the "before" side of
// its diff, so without it the caller reviews a preview that only shows what the
// code would become. And on apply, Serializer.applyChange verifies OldText
// against the bytes actually at those offsets, turning a stale-offset bug into
// a clean error instead of a corrupted file.
//
// Changes whose file or offsets are not found in the workspace are left as-is.
func FillOldText(ws *wstypes.Workspace, changes []wstypes.Change) []wstypes.Change {
	contents := FileContents(ws)

	for i := range changes {
		c := &changes[i]
		if c.Delete || c.OldText != "" {
			continue
		}

		content, ok := contents[c.File]
		if !ok {
			continue
		}

		if c.Start < 0 || c.End > len(content) || c.Start >= c.End {
			continue
		}

		c.OldText = string(content[c.Start:c.End])
	}

	return changes
}

// ChangesToPlan creates a RefactoringPlan from a set of changes.
func ChangesToPlan(changes []wstypes.Change) *wstypes.RefactoringPlan {
	affectedSet := make(map[string]bool)
	for _, c := range changes {
		affectedSet[c.File] = true
	}

	var affected []string
	for f := range affectedSet {
		affected = append(affected, f)
	}

	return &wstypes.RefactoringPlan{
		Changes:       changes,
		AffectedFiles: affected,
	}
}
