package navigation

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// importable returns what the file can import.
func (q *completion) importable() (*analysis.ImportScope, error) {
	if q.scope == nil {
		scope, err := q.s.importScope(q.path)
		if err != nil {
			return nil, fmt.Errorf("completion importable: %w", err)
		}

		q.scope = scope
	}

	return q.scope, nil
}

// importing returns the insertion that imports the package at importPath under
// name, or false when the file's imports cannot be read or added to.
func (c *checked) importing(importPath, name string) (*Insertion, bool) {
	spec := strconv.Quote(importPath)
	if analysis.AssumedName(importPath) != name {
		spec = name + " " + spec
	}

	fset := token.NewFileSet()

	// What follows the imports need not parse.
	file, err := parser.ParseFile(fset, c.path, c.content, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		return nil, false
	}

	changes := insert(fset, c.path, c.content, file, []string{spec})
	if len(changes) == 0 {
		return nil, false
	}

	return &Insertion{Offset: changes[0].Start, Text: changes[0].NewText}, true
}

// external reports whether the file is of an external test, which nothing
// imports.
func (c *checked) external() bool {
	return strings.HasSuffix(c.path, "_test.go") && strings.HasSuffix(c.file.Name.Name, "_test")
}

// unimportedPackages adds the packages that what was typed begins the name of,
// for names that nothing in scope has.
func (c *checked) unimportedPackages(taken map[string]bool, expected expectation) error {
	// With nothing typed it would be all there are.
	if c.prefix == "" {
		c.incomplete = true
		return nil
	}

	scope, err := c.importable()
	if err != nil {
		return fmt.Errorf("unimported packages: %w", err)
	}

	names, packages, err := scope.All()
	if err != nil {
		return fmt.Errorf("unimported packages: %w", err)
	}

	used := c.packageImports()

	for i, p := range packages {
		name := names[i]
		quality, ok := matchTyped(name, c.prefix)

		if !ok || quality > 1 || taken[name] || !c.external() && scope.Imports(p) {
			continue
		}

		add, ok := c.importing(p.Path, name)
		if !ok {
			return nil
		}

		found := candidate{
			Kind: PackageCompletion, Detail: strconv.Quote(p.Path), Import: add,
			fit: fitsUnknown, distance: ofOther + int(p.Rank), used: -len(p.Path),
		}
		// What the package's other files import is as good as imported.
		if used[p.Path] {
			found.distance = ofImport
		}

		switch {
		case expected.selected:
			found.fit = fitsExactly
		case expected.want != nil:
			found.fit = fitsPoorly
		}

		c.add(name, found)
	}

	return nil
}

// unimportedMembers adds what is declared by the packages that name can stand
// for: the one that organizing imports would add, or else each there is.
func (c *checked) unimportedMembers(sel *ast.SelectorExpr, name string) error {
	scope, err := c.importable()
	if err != nil {
		return fmt.Errorf("unimported members: %w", err)
	}

	by := provider{scope: scope, path: c.path, external: c.external()}

	chosen, err := by.find(name, nil)
	if err != nil {
		return fmt.Errorf("unimported members: %w", err)
	}

	if chosen != "" {
		p, ok := scope.Lookup(chosen)
		if ok && c.offer(sel, scope, name, p) {
			return nil
		}
	}

	named, err := scope.Named(name)
	if err != nil {
		return fmt.Errorf("unimported members: %w", err)
	}

	for _, p := range withoutLaterVersions(named) {
		if p.Path != chosen && (c.external() || !scope.Imports(p)) {
			c.offer(sel, scope, name, p)
		}
	}

	return nil
}

// offer adds the declarations of p, imported as name, and reports whether any
// matched.
func (c *checked) offer(sel *ast.SelectorExpr, scope *analysis.ImportScope, name string, p analysis.Importable) bool {
	add, ok := c.importing(p.Path, name)
	if !ok {
		return false
	}

	types := c.inType(c.stack)
	expected := c.expect(c.stack)
	counted := c.selected(sel.X)
	before := len(c.candidates)

	for _, d := range scope.Declarations(p) {
		if types && d.Keyword != token.TYPE {
			continue
		}

		found := c.declaration(d, p.Path, expected)
		found.Import, found.distance = add, int(p.Rank)
		found.here, found.alike, found.used = counted.here[d.Name], counted.operand[d.Name], counted.all[d.Name]
		c.add(d.Name, found)
	}

	return len(c.candidates) > before
}

// declaredIn adds the declarations of the imported package at importPath,
// going by its syntax.
func (c *checked) declaredIn(importPath string) error {
	scope, err := c.importable()
	if err != nil {
		return fmt.Errorf("declared in: %w", err)
	}

	p, ok := scope.Lookup(importPath)
	if !ok {
		return nil
	}

	types := c.inType(c.stack)
	expected := c.expect(c.stack)

	for _, d := range scope.Declarations(p) {
		if !types || d.Keyword == token.TYPE {
			c.add(d.Name, c.declaration(d, importPath, expected))
		}
	}

	return nil
}

// declaration is the candidate for d, of the package at importPath.
func (c *checked) declaration(d analysis.ImportedDecl, importPath string, expected expectation) candidate {
	found := candidate{
		Label: d.Name, Kind: keywordKinds[d.Keyword], Detail: strings.TrimSpace(d.Signature + " (from " + strconv.Quote(importPath) + ")"),
		Declared: &DocPlace{Path: d.At.Filename, Line: d.At.Line, Column: d.At.Column, Name: d.Name},
		fit:      fitsUnknown,
	}

	switch {
	case expected.called && d.Keyword != token.FUNC && d.Keyword != token.TYPE:
		found.fit = fitsNot
	case (expected.called || expected.statement) && d.Keyword == token.FUNC:
		found.fit = fitsExactly
	case expected.statement:
		found.fit = fitsPoorly
	}

	rest := strings.TrimLeft(string(c.content[c.end:]), " \t")
	if d.Keyword == token.FUNC && !strings.HasPrefix(rest, "(") && !strings.HasPrefix(rest, "[") {
		found.Snippet = callSnippet(d.Name, d.Params, false)
	}

	return found
}

// importPaths adds the paths that the import being written can have.
func (q *completion) importPaths(at lexed) error {
	scope, err := q.importable()
	if err != nil {
		return fmt.Errorf("import paths: %w", err)
	}

	_, packages, err := scope.All()
	if err != nil {
		return fmt.Errorf("import paths: %w", err)
	}

	q.start, q.end = at.from, at.to
	q.prefix = string(q.content[at.from:q.offset])
	written := make(map[string]bool)

	file, _ := parser.ParseFile(token.NewFileSet(), q.path, q.content, parser.ImportsOnly)
	if file != nil {
		for _, spec := range file.Imports {
			written[strings.Trim(spec.Path.Value, "`\"")] = true
		}
	}

	// The package's own is not one to import.
	self := ""

	pkg, ok, err := q.s.PackageOf(q.path)
	if err == nil && ok && !strings.HasSuffix(q.path, "_test.go") {
		self = analysis.ComputeImportPath(pkg.View.Workspace, filepath.Dir(q.path))
	}

	for _, p := range packages {
		if p.Path == self || written[p.Path] && p.Path != string(q.content[at.from:at.to]) {
			continue
		}

		q.add(p.Path, candidate{Kind: PathCompletion, distance: int(p.Rank), used: -strings.Count(p.Path, "/")})
	}

	return nil
}

// packageImports returns the paths that the files of the package import.
func (c *checked) packageImports() map[string]bool {
	out := make(map[string]bool)

	for _, f := range c.files {
		for _, spec := range f.Imports {
			out[strings.Trim(spec.Path.Value, "`\"")] = true
		}
	}

	return out
}
