package navigation

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/fixes"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

// FixImports returns the text of the .go file at path with the imports it does
// not use removed and those it lacks added, ungrouped. A file with a syntax
// error stays as it is, as does an import whose package cannot be read.
func (s *Snapshot) FixImports(ctx context.Context, path string) ([]byte, error) {
	content, err := s.ReadFile(path)
	if err != nil {
		return nil, err
	}

	fset := token.NewFileSet()

	// The parser resolves what the file declares itself; the rest is in Unresolved.
	file, err := parser.ParseFile(fset, path, content, parser.ParseComments)
	if err != nil {
		return content, nil //nolint:nilerr // see above
	}

	scope, err := s.importScope(path)
	if err != nil {
		return nil, err
	}

	used := make(map[string]bool)
	for _, id := range file.Unresolved {
		used[id.Name] = true
	}

	unused, taken := unusedImports(scope, file, used)

	missing, err := missingImports(ctx, scope, path, file, taken)
	if err != nil {
		return nil, err
	}

	var insertions []string
	for _, name := range slices.Sorted(maps.Keys(missing)) {
		insertions = append(insertions, missing[name])
	}

	changes := insert(fset, path, content, file, insertions)
	changes = append(changes, fixes.ImportRemovals(fset, path, content, file, unused, changes)...)

	if len(changes) == 0 {
		return content, nil
	}

	return refactor.NewSerializer().ApplyChangesToContent(content, changes)
}

// AddImport returns the text of the file at path with the import of the package
// that name stands for added, and its spec. Both are empty when the file names
// no package to import by it.
func (s *Snapshot) AddImport(ctx context.Context, path, name string) (content []byte, spec string, err error) {
	content, err = s.ReadFile(path)
	if err != nil {
		return nil, "", err
	}

	fset := token.NewFileSet()

	file, err := parser.ParseFile(fset, path, content, parser.ParseComments)
	if err != nil {
		return nil, "", nil //nolint:nilerr // a broken file is left as it is
	}

	scope, err := s.importScope(path)
	if err != nil {
		return nil, "", err
	}

	_, taken := unusedImports(scope, file, nil)

	missing, err := missingImports(ctx, scope, path, file, taken)
	if err != nil || missing[name] == "" {
		return nil, "", err
	}

	content, err = refactor.NewSerializer().ApplyChangesToContent(content, insert(fset, path, content, file, []string{missing[name]}))

	return content, missing[name], err
}

// importScope returns what the file at path can import, under the build
// configuration that builds it.
func (s *Snapshot) importScope(path string) (*analysis.ImportScope, error) {
	config := analysis.DefaultBuildConfig()

	pkg, ok, err := s.PackageOf(path)
	if err != nil {
		return nil, err
	}

	if ok {
		config = pkg.View.Config
	}

	goroot, modcache, err := s.n.goDirs()
	if err != nil {
		return nil, err
	}

	loaded := func(dir string) []*analysis.SourceFile {
		m := s.n.moduleOf(filepath.Join(dir, "x.go"))
		if m == nil {
			return nil
		}

		return m.set.Sources().Dir(dir)
	}

	return s.n.packages.Scope(filepath.Dir(path), config, analysis.ImportDirs{
		GoRoot: goroot, ModCache: modcache, Loaded: loaded, Overlay: s.n.open,
	})
}

// unusedImports returns the imports of file that none of used names, and the
// names that the file's imports take.
func unusedImports(scope *analysis.ImportScope, file *ast.File, used map[string]bool) (unused map[*ast.ImportSpec]bool, taken map[string]bool) {
	unused, taken = make(map[*ast.ImportSpec]bool), make(map[string]bool)

	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || importPath == "C" {
			continue
		}

		var names []string

		switch {
		case spec.Name == nil:
			names = scope.DeclaredNames(importPath)
			taken[analysis.AssumedName(importPath)] = true
		case spec.Name.Name == "_" || spec.Name.Name == ".":
			continue
		default:
			names = []string{spec.Name.Name}
		}

		isUsed := slices.ContainsFunc(names, func(n string) bool { return used[n] })
		for _, name := range names {
			taken[name] = true
		}

		// Whether a package that cannot be read is used is not known.
		if !isUsed && len(names) > 0 && len(scope.DeclaredNames(importPath)) > 0 {
			unused[spec] = true
		}
	}

	return unused, taken
}

// missingImports returns, by name, the specs to add for the packages that file,
// at path, names and does not import.
func missingImports(
	ctx context.Context, scope *analysis.ImportScope, path string, file *ast.File, taken map[string]bool,
) (map[string]string, error) {
	wanted := make(map[string][]string) // what is selected from a name that nothing declares

	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}

		x, ok := sel.X.(*ast.Ident)
		if ok && x.Obj == nil && x.Name != "C" && x.Name != "_" && !taken[x.Name] && gotypes.Universe.Lookup(x.Name) == nil {
			wanted[x.Name] = append(wanted[x.Name], sel.Sel.Name)
		}

		return true
	})

	specs := make(map[string]string)
	if len(wanted) == 0 {
		return specs, nil
	}

	declared := scope.DeclaredIn(filepath.Dir(path), file.Name.Name)
	external := strings.HasSuffix(path, "_test.go") && strings.HasSuffix(file.Name.Name, "_test")

	by := provider{scope: scope, path: path, external: external}

	for _, name := range slices.Sorted(maps.Keys(wanted)) {
		if declared[name] {
			continue
		}

		err := ctx.Err()
		if err != nil {
			return nil, err
		}

		found, err := by.find(name, wanted[name])
		if err != nil {
			return nil, err
		}

		if found == "" {
			continue
		}

		spec := strconv.Quote(found)
		if analysis.AssumedName(found) != name {
			spec = name + " " + spec
		}

		specs[name] = spec
	}

	return specs, nil
}

// provider returns the path of the package that name stands for, which
// declares all of selected, or "" when that is not clear. What the other files
// of the package, or else of the module, import under name comes before the
// rank.
type provider struct {
	scope    *analysis.ImportScope
	path     string // of the file
	external bool   // the file is of an external test, which nothing imports
}

func (p provider) find(name string, selected []string) (string, error) {
	declares := func(c analysis.Importable) bool {
		exports := p.scope.Exports(c)
		lacks := slices.ContainsFunc(selected, func(s string) bool { return !exports[s] })

		return !lacks && (p.external || !p.scope.Imports(c))
	}

	// The bytes of math/rand can be guessed: they are never taken for those of
	// crypto/rand, whatever other files import.
	secure, ok := p.scope.Lookup("crypto/rand")
	guessable := name == "rand" && slices.Contains(selected, "Read") && ok && declares(secure)

	fits := func(c analysis.Importable) bool {
		return declares(c) && (!guessable || c.Path != "math/rand")
	}

	found, decided := p.imported(name, []string{filepath.Dir(p.path)}, fits)
	if decided {
		return found, nil
	}

	dirs, err := p.scope.ModuleDirs()
	if err != nil {
		return "", err
	}

	found, decided = p.imported(name, dirs, fits)
	if decided {
		return found, nil
	}

	return p.ranked(name, fits)
}

// imported decides by what the files of dirs import under name: the one that
// fits, or none when several do or one cannot be read. It leaves open a name
// that nothing fitting is imported under.
func (p provider) imported(name string, dirs []string, fits func(analysis.Importable) bool) (found string, decided bool) {
	var fitting []string

	for _, importPath := range p.scope.ImportedAs(name, dirs, p.path) {
		c, ok := p.scope.Lookup(importPath)
		if !ok {
			return "", true
		}

		if fits(c) {
			fitting = append(fitting, importPath)
		}
	}

	if len(fitting) == 1 {
		return fitting[0], true
	}

	return "", len(fitting) > 1
}

// ranked is the one fitting package called name of the preferred rank that has
// any.
func (p provider) ranked(name string, fits func(analysis.Importable) bool) (string, error) {
	candidates, err := p.scope.Named(name)
	if err != nil {
		return "", err
	}

	var found []analysis.Importable

	for _, c := range candidates {
		if len(found) > 0 && c.Rank != found[0].Rank {
			break
		}

		if fits(c) {
			found = append(found, c)
		}
	}

	found = withoutLaterVersions(found)
	if len(found) != 1 || p.scope.Blocked(found[0].Rank) {
		return "", nil
	}

	return found[0].Path, nil
}

// withoutLaterVersions leaves out a standard package such as math/rand/v2
// where math/rand does as well: else no name of encoding/json, which has a v2,
// would be imported.
func withoutLaterVersions(found []analysis.Importable) []analysis.Importable {
	paths := make(map[string]bool, len(found))
	for _, p := range found {
		paths[p.Path] = true
	}

	return slices.DeleteFunc(found, func(p analysis.Importable) bool {
		_, err := strconv.Atoi(strings.TrimPrefix(path.Base(p.Path), "v"))
		return err == nil && p.Rank == analysis.FromStandardLibrary && paths[path.Dir(p.Path)]
	})
}

// insert returns the change that writes specs into file, or none when the line
// they go after holds other code.
func insert(fset *token.FileSet, path string, content []byte, file *ast.File, specs []string) []types.Change {
	if len(specs) == 0 {
		return nil
	}

	offset := func(p token.Pos) int { return fset.PositionFor(p, false).Offset }
	var last *ast.GenDecl // an import that is not cgo's alone

	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.IMPORT {
			continue
		}

		if len(gd.Specs) == 1 {
			spec, ok := gd.Specs[0].(*ast.ImportSpec)
			if ok && spec.Path.Value == `"C"` {
				continue
			}
		}

		last = gd

		if gd.Lparen.IsValid() {
			break
		}
	}

	var (
		at   int
		text string
	)

	free := true

	switch {
	case last != nil && last.Lparen.IsValid():
		at = offset(last.Rparen)
		text = "\t" + strings.Join(specs, "\n\t") + "\n"

		if content[at-1] != '\n' {
			text = "\n" + text
		}
	case last != nil:
		at, free = lineEnd(content, offset(last.End()))
		text = "\nimport " + strings.Join(specs, "\nimport ")
	default:
		at, free = lineEnd(content, offset(file.Name.End()))
		text = "\n\nimport " + specs[0]

		if len(specs) > 1 {
			text = "\n\nimport (\n\t" + strings.Join(specs, "\n\t") + "\n)"
		}
	}

	if !free {
		return nil
	}

	return []types.Change{{File: path, Start: at, End: at, NewText: text, Description: "Add import"}}
}

// lineEnd returns the end of the line that at is on, past the comments that
// start on it, or false when other code follows on the line.
func lineEnd(content []byte, at int) (int, bool) {
	for at < len(content) {
		rest := content[at:]

		switch {
		case rest[0] == '\n':
			return at, true
		case bytes.HasPrefix(rest, []byte("//")):
			line, _, _ := bytes.Cut(rest, []byte("\n"))
			return at + len(line), true
		case bytes.HasPrefix(rest, []byte("/*")):
			comment, _, _ := bytes.Cut(rest, []byte("*/"))
			at += len(comment) + len("*/")
		case strings.IndexByte(" \t\r;", rest[0]) >= 0:
			at++
		default:
			return 0, false
		}
	}

	return at, true
}
