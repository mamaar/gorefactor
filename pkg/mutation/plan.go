package mutation

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"go/ast"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/mutation/gorefactormut"
	"github.com/mamaar/gorefactor/pkg/types"
)

// Scope selects mutants by where they start. Empty fields select everything.
type Scope struct {
	Package  string // folder or import path
	File     string // absolute or relative to the workspace root
	Function string // Name or Type.Method
	// ChangedSince is a git revision: only lines that differ from it count,
	// with those of untracked files.
	ChangedSince string
}

// Plan is everything a run needs. It holds no part of the workspace, which may
// change once the plan is made.
type Plan struct {
	Mutants []Mutant
	// Skipped maps the import path of each package that mutants cannot be made
	// or built for to the reason.
	Skipped map[string]string
	// Generating and Switching are the times the two steps took.
	Generating, Switching time.Duration

	root        string
	flags       []string // of the go command
	files       map[string][]byte
	unsupported map[int]bool // indices of mutants without a working switch
	ignored     map[string]string
	suites      []*suite
}

// suite is the tests of one folder, which become one test binary.
type suite struct {
	name       string // folder relative to the root, slash-separated
	importPath string
	dir        string
	uses       map[string]bool // import paths of the packages with mutants it can reach
	tests      []string
	files      map[string][]byte // generated, by absolute path
}

// NewPlan generates the mutants in scope and the sources and tests to run them
// with. Packages are type-checked as needed.
func NewPlan(v *analysis.View, scope Scope) (*Plan, error) {
	ws := v.Workspace

	files, err := runtimeFiles(ws)
	if err != nil {
		return nil, err
	}

	selected, err := newSelector(ws, scope)
	if err != nil {
		return nil, err
	}

	ignored, err := Ignored(ws.RootPath)
	if err != nil {
		return nil, err
	}

	p := &Plan{Skipped: make(map[string]string), root: ws.RootPath, files: files, unsupported: make(map[int]bool), ignored: ignored}

	if len(v.Config.Tags) > 0 {
		p.flags = []string{"-tags=" + strings.Join(v.Config.Tags, ",")}
	}

	for _, dir := range slices.Sorted(maps.Keys(ws.Packages)) {
		pkg := ws.Packages[dir]
		if len(pkg.Files) == 0 || !selected.hasPackage(pkg) {
			continue
		}

		v.Parser.EnsureTypeChecked(ws, pkg)

		err := p.add(ws, pkg, selected)
		if err != nil {
			p.Skipped[pkg.ImportPath] = err.Error()
		}
	}

	if len(p.Mutants) > gorefactormut.MaxID {
		return nil, fmt.Errorf("%d mutants are more than one run can hold, narrow the scope", len(p.Mutants))
	}

	p.addSuites(ws)

	return p, nil
}

func (p *Plan) add(ws *types.Workspace, pkg *types.Package, selected *selector) error {
	start := time.Now()

	mutants, err := Generate(ws, pkg)
	if err != nil {
		return err
	}

	mutants = slices.DeleteFunc(mutants, func(m Mutant) bool { return !selected.has(m) })
	p.Generating += time.Since(start)

	if len(mutants) == 0 {
		return nil
	}

	start = time.Now()

	sw, err := newSwitched(ws, pkg, mutants, len(p.Mutants)+1)
	if err != nil {
		return err
	}

	p.Switching += time.Since(start)

	for _, i := range sw.unsupported {
		p.unsupported[len(p.Mutants)+i] = true
	}

	maps.Copy(p.files, sw.files)
	p.Mutants = append(p.Mutants, mutants...)

	return nil
}

// addSuites finds the tests that can reach a package with mutants.
func (p *Plan) addSuites(ws *types.Workspace) {
	mutated := make(map[string]bool)
	for _, m := range p.Mutants {
		mutated[m.Package] = true
	}

	for _, dir := range slices.Sorted(maps.Keys(ws.Packages)) {
		pkg := ws.Packages[dir]

		s := &suite{importPath: pkg.ImportPath, dir: dir, uses: make(map[string]bool), files: make(map[string][]byte)}

		for importPath := range testImports(ws, pkg) {
			if mutated[importPath] {
				s.uses[importPath] = true
			}
		}

		if len(s.uses) == 0 {
			continue
		}

		s.addTests(ws, pkg)

		if len(s.tests) > 0 {
			rel, _ := filepath.Rel(ws.RootPath, dir)
			s.name = filepath.ToSlash(rel)
			p.suites = append(p.suites, s)
		}
	}
}

// testImports returns the workspace packages linked into the tests of pkg.
func testImports(ws *types.Workspace, pkg *types.Package) map[string]bool {
	dirs := []string{pkg.Dir}

	for _, file := range pkg.TestFiles {
		for _, spec := range file.AST.Imports {
			dir, ok := ws.ImportToPath[strings.Trim(spec.Path.Value, "`\"")]
			if ok {
				dirs = append(dirs, dir)
			}
		}
	}

	found := make(map[string]bool)

	for _, dir := range dirs {
		found[importPathOf(ws, dir)] = true

		for _, dep := range ws.Dependencies.PackageDeps[dir] {
			found[importPathOf(ws, dep)] = true
		}
	}

	return found
}

func importPathOf(ws *types.Workspace, dir string) string {
	pkg := ws.Packages[dir]
	if pkg == nil {
		return ""
	}

	return pkg.ImportPath
}

//go:embed gorefactormut/mut.go gorefactormut/plan.go gorefactormut/drive/drive.go
var runtimeSource embed.FS

const (
	switchName = "gorefactormut"
	// switchIdent is the name mutated files import the switches by, one that
	// their own code will not have.
	switchIdent = "gorefactormut_switch_"
)

// switchPath is the import path the switches have in the module under test.
func switchPath(ws *types.Workspace) string { return path.Join(ws.Module.Path, "internal", switchName) }

// runtimeFiles returns the packages that switch mutants and drive tests, by
// the paths they would have in the module of ws.
func runtimeFiles(ws *types.Workspace) (map[string][]byte, error) {
	if ws.Module == nil {
		return nil, fmt.Errorf("%s has no go.mod", ws.RootPath)
	}

	files := make(map[string][]byte)

	for _, name := range []string{"mut.go", "plan.go", "drive/drive.go"} {
		content, err := runtimeSource.ReadFile(path.Join(switchName, name))
		if err != nil {
			return nil, fmt.Errorf("read the embedded runtime: %w", err)
		}

		own := []byte(`"github.com/mamaar/gorefactor/pkg/mutation/gorefactormut"`)
		content = bytes.ReplaceAll(content, own, []byte(`"`+switchPath(ws)+`"`))
		files[filepath.Join(ws.RootPath, "internal", switchName, filepath.FromSlash(name))] = content
	}

	return files, nil
}

// addTests lists the tests of pkg and generates the files that register them.
// The package and its external tests each need one.
func (s *suite) addTests(ws *types.Workspace, pkg *types.Package) {
	byPackage := make(map[string][]string)

	for _, name := range slices.Sorted(maps.Keys(pkg.TestFiles)) {
		file := pkg.TestFiles[name].AST
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && isTest(fn) {
				byPackage[file.Name.Name] = append(byPackage[file.Name.Name], fn.Name.Name)
			}
		}
	}

	own := byPackage[pkg.Name]
	// Whichever file comes first holds the test that drives the others.
	driver := "func TestGorefactorMutants(t *gorefactortesting.T) { gorefactordrive.Run(t) }\n"

	for _, clause := range slices.Sorted(maps.Keys(byPackage)) {
		var buf strings.Builder

		fmt.Fprintf(&buf, "package %s\n\nimport (\n\tgorefactortesting \"testing\"\n\n\tgorefactordrive %q\n)\n\nfunc init() {\n",
			clause, switchPath(ws)+"/drive")

		for _, test := range byPackage[clause] {
			name := test
			if clause != pkg.Name && slices.Contains(own, test) {
				name = clause + "." + test
			}

			fmt.Fprintf(&buf, "\tgorefactordrive.Register(%q, %s)\n", name, test)

			s.tests = append(s.tests, name)
		}

		buf.WriteString("}\n\nvar _ *gorefactortesting.T\n\n" + driver)
		driver = ""

		s.files[filepath.Join(s.dir, "gorefactor_mutants_"+clause+"_test.go")] = []byte(buf.String())
	}
}

// isTest reports whether go test runs fn as a test.
func isTest(fn *ast.FuncDecl) bool {
	rest, ok := strings.CutPrefix(fn.Name.Name, "Test")
	if !ok || fn.Recv != nil || fn.Type.TypeParams != nil || fn.Type.Params.NumFields() != 1 {
		return false
	}

	first, _ := utf8.DecodeRuneInString(rest)
	if rest != "" && unicode.IsLower(first) {
		return false
	}

	ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}

	sel, ok := ptr.X.(*ast.SelectorExpr)

	return ok && sel.Sel.Name == "T"
}

// selector tells which mutants a Scope holds.
type selector struct {
	root    string
	dir     string // of the only package, or empty
	file    string // relative to the root, or empty
	fn      string
	changed map[string][]lines // by file relative to the root; nil for all lines
}

var errNoSuchPackage = errors.New("no such package in the workspace")

func newSelector(ws *types.Workspace, scope Scope) (*selector, error) {
	sel := &selector{root: ws.RootPath, fn: scope.Function}

	if scope.Package != "" {
		sel.dir = types.ResolvePackagePath(ws, scope.Package)
		if ws.Packages[sel.dir] == nil {
			return nil, fmt.Errorf("%s: %w", scope.Package, errNoSuchPackage)
		}
	}

	if scope.File != "" {
		sel.file = filepath.ToSlash(filepath.Clean(scope.File))

		if filepath.IsAbs(scope.File) {
			rel, err := filepath.Rel(ws.RootPath, scope.File)
			if err != nil {
				return nil, fmt.Errorf("scope: %w", err)
			}

			sel.file = filepath.ToSlash(rel)
		}

		dir, name := filepath.Split(filepath.Join(ws.RootPath, filepath.FromSlash(sel.file)))

		pkg := ws.Packages[filepath.Clean(dir)]
		if pkg == nil || pkg.Files[name] == nil {
			return nil, fmt.Errorf("%s is not a non-test file of a package in the workspace", scope.File)
		}
	}

	if scope.ChangedSince != "" {
		var err error

		sel.changed, err = changedLines(ws.RootPath, scope.ChangedSince)
		if err != nil {
			return nil, err
		}
	}

	return sel, nil
}

// hasPackage reports whether pkg can hold selected mutants.
func (s *selector) hasPackage(pkg *types.Package) bool {
	if s.dir != "" && s.dir != pkg.Dir {
		return false
	}

	if s.file == "" && s.changed == nil {
		return true
	}

	for _, file := range pkg.Files {
		rel, err := filepath.Rel(s.root, file.Path)
		if err != nil {
			continue
		}

		rel = filepath.ToSlash(rel)
		if rel == s.file || s.changed[rel] != nil {
			return true
		}
	}

	return false
}

func (s *selector) has(m Mutant) bool {
	if s.file != "" && m.File != s.file || s.fn != "" && m.Func != s.fn {
		return false
	}

	return s.changed == nil || slices.ContainsFunc(s.changed[m.File], func(l lines) bool { return l.first <= m.Line && m.Line <= l.last })
}
