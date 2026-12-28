package refactor

// What the generators of code share: a type-checked file, the names its code
// refers to packages by, and a plan that is verified to compile.

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/ast/inspector"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// generator writes code into files of one workspace.
type generator struct {
	ws     *types.Workspace
	parser *analysis.GoParser
	// imports holds, by path, what is written into each file.
	imports map[string]*interfaceImports
	changes []types.Change
}

func (e *DefaultEngine) generator(ws *types.Workspace) *generator {
	return &generator{ws: ws, parser: e.parserFor(ws), imports: make(map[string]*interfaceImports)}
}

// at returns the file at path, type-checked, with the syntax at offset, the
// outermost node first.
func (g *generator) at(path string, offset int) (*evaluator, []inspector.Cursor, error) {
	e, err := newEvaluator(g.ws, path, g.parser)
	if err != nil {
		return nil, nil, err
	}

	// A test file with type errors is left out of its package's types, and
	// the code to repair is in such a file.
	if e.pkg.ExcludedTestFiles[filepath.Base(path)] != nil {
		g.checkWithTests(e)
	}

	tokens := g.ws.FileSet.File(e.file.AST.FileStart)
	if offset < 0 || offset > tokens.Size() {
		return nil, nil, refuseGenerating("the position is outside the file")
	}

	pos := tokens.Pos(offset)

	var found []inspector.Cursor

	for c := range e.root.Preorder() {
		n := c.Node()
		if n.Pos() <= pos && pos <= n.End() {
			found = append(found, c)
		}
	}

	return e, found, nil
}

// checkWithTests type-checks the files that make up a package with that of e,
// errors and all.
func (g *generator) checkWithTests(e *evaluator) {
	inPackage, external := packageFileGroups(e.pkg)
	files, path := inPackage, e.pkg.ImportPath

	if slices.Contains(external, e.file) {
		files, path = external, path+"_test"
	}

	syntax := make([]*ast.File, len(files))
	for i, f := range files {
		syntax[i] = f.AST
	}

	e.info = &gotypes.Info{
		Types:      make(map[ast.Expr]gotypes.TypeAndValue),
		Defs:       make(map[*ast.Ident]gotypes.Object),
		Uses:       make(map[*ast.Ident]gotypes.Object),
		Selections: make(map[*ast.SelectorExpr]*gotypes.Selection),
		Scopes:     make(map[ast.Node]*gotypes.Scope),
		Implicits:  make(map[ast.Node]gotypes.Object),
		Instances:  make(map[*ast.Ident]gotypes.Instance),
	}
	conf := analysis.NewTypesConfig(g.parser.Importer(), analysis.PackageGoVersion(g.ws, e.pkg.Dir), func(error) {})
	// The errors are what is being repaired.
	e.typesPkg, _ = conf.Check(path, g.ws.FileSet, syntax, e.info)
}

// last returns the innermost node of found that is a T.
func last[T ast.Node](found []inspector.Cursor) (node T, at inspector.Cursor, ok bool) {
	for _, c := range slices.Backward(found) {
		n, is := c.Node().(T)
		if is {
			return n, c, true
		}
	}

	return node, inspector.Cursor{}, false
}

func refuseGenerating(format string, args ...any) error {
	return &types.RefactorError{Type: types.InvalidOperation, Message: fmt.Sprintf(format, args...)}
}

// importsOf returns how file of pkg names the packages that code written into
// it refers to.
func (g *generator) importsOf(pkg *types.Package, file *types.File) *interfaceImports {
	i := g.imports[file.Path]
	if i == nil {
		i = &interfaceImports{ws: g.ws, target: pkg, file: file, taken: declaredNames(pkg), names: make(map[string]string)}
		g.imports[file.Path] = i
	}

	return i
}

// typeText writes t as the file of imports names it, or refuses a type it cannot.
func typeText(t gotypes.Type, imports *interfaceImports) (string, error) {
	err := nameable(t, imports)
	if err != nil {
		return "", err
	}

	return gotypes.TypeString(t, imports.qualifier), nil
}

// nameable refuses types that another package has to itself, and types that are
// not known.
func nameable(t gotypes.Type, imports *interfaceImports) error {
	own := packagePathToImportPath(imports.ws, imports.target.Path)
	seen := map[gotypes.Type]bool{}

	var walk func(t gotypes.Type) error

	walk = func(t gotypes.Type) error {
		if t == nil || seen[t] {
			return nil
		}

		seen[t] = true

		switch t := t.(type) {
		case *gotypes.Basic:
			if t.Kind() == gotypes.Invalid {
				return refuseGenerating("a type here is not known: does the code compile?")
			}
		case *gotypes.Named:
			obj := t.Obj()
			if obj.Pkg() != nil {
				if !obj.Exported() && obj.Pkg().Path() != own {
					return refuseGenerating("%s of %s is unexported", obj.Name(), obj.Pkg().Path())
				}

				if obj.Parent() != nil && obj.Parent() != obj.Pkg().Scope() {
					return refuseGenerating("%s is declared inside a function", obj.Name())
				}
			}

			for t := range t.TypeArgs().Types() {
				err := walk(t)
				if err != nil {
					return err
				}
			}
		case *gotypes.Signature:
			err := walk(t.Params())
			if err != nil {
				return err
			}

			return walk(t.Results())
		case *gotypes.Tuple:
			for v := range t.Variables() {
				err := walk(v.Type())
				if err != nil {
					return err
				}
			}
		case *gotypes.Map:
			err := walk(t.Key())
			if err != nil {
				return err
			}

			return walk(t.Elem())
		case interface{ Elem() gotypes.Type }:
			return walk(t.Elem())
		case *gotypes.Struct:
			for f := range t.Fields() {
				err := walk(f.Type())
				if err != nil {
					return err
				}
			}
		}

		return nil
	}

	return walk(t)
}

// zeroValue writes the zero value of t.
func zeroValue(t gotypes.Type, imports *interfaceImports) (string, error) {
	if _, param := gotypes.Unalias(t).(*gotypes.TypeParam); param {
		text, err := typeText(t, imports)

		return "*new(" + text + ")", err
	}

	switch u := t.Underlying().(type) {
	case *gotypes.Basic:
		switch {
		case u.Info()&gotypes.IsBoolean != 0:
			return "false", nil
		case u.Info()&gotypes.IsString != 0:
			return `""`, nil
		case u.Info()&gotypes.IsNumeric != 0:
			return "0", nil
		case u.Kind() == gotypes.UnsafePointer:
			return "nil", nil
		}

		return "", refuseGenerating("a type here is not known: does the code compile?")
	case *gotypes.Struct, *gotypes.Array:
		text, err := typeText(t, imports)

		return text + "{}", err
	}

	return "nil", nil
}

// insert adds text at offset of file.
func (g *generator) insert(file *types.File, offset int, text, what string) {
	g.changes = append(g.changes, types.Change{File: file.Path, Start: offset, End: offset, NewText: text, Description: what})
}

func (g *generator) offset(pos token.Pos) int { return g.ws.FileSet.Position(pos).Offset }

// ownLine tells where to write lines before what is at offset of file: at the
// start of its line, when nothing but its indentation comes before it there.
func (g *generator) ownLine(file *types.File, offset int) (at int, indent string, ok bool) {
	before := bytes.TrimRight(file.OriginalContent[:offset], " \t")
	if !bytes.HasSuffix(before, []byte("\n")) {
		return offset, "", false
	}

	return len(before), string(file.OriginalContent[len(before):offset]), true
}

// planForType is plan for a change of the type that pkg declares, which the
// packages that see it have to compile with.
func (g *generator) planForType(what string, pkg *types.Package) (*types.RefactoringPlan, error) {
	return g.plan(what, append(dependentsOf(g.ws, pkg), pkg)...)
}

// plan returns the changes and the imports they need. It refuses a result that
// does not compile where the code did.
func (g *generator) plan(what string, also ...*types.Package) (*types.RefactoringPlan, error) {
	if len(g.changes) == 0 {
		return nil, refuseGenerating("there is nothing to generate here")
	}

	plan := &types.RefactoringPlan{Reversible: true, Impact: &types.ImpactAnalysis{}}

	for _, path := range slices.Sorted(maps.Keys(g.imports)) {
		i := g.imports[path]

		err := checkImports(g.ws, i)
		if err != nil {
			return nil, err
		}

		change := generateNeededImportsChange(g.ws, i.file, i.needed)
		if change != nil {
			g.changes = append(g.changes, *change)
		}
	}

	for _, c := range g.changes {
		if !slices.Contains(plan.AffectedFiles, c.File) {
			plan.AffectedFiles = append(plan.AffectedFiles, c.File)
		}
	}

	plan.Changes, plan.Impact.AffectedFiles = g.changes, plan.AffectedFiles

	err := requireCompiles(g.ws, plan, g.parser.Importer(), what, also...)
	if err != nil {
		return nil, err
	}

	return plan, nil
}

// declaredIn returns the package and the file of the workspace that declare
// obj.
func (g *generator) declaredIn(obj gotypes.Object) (*types.Package, *types.File, error) {
	if obj.Pkg() != nil {
		path := g.ws.FileSet.Position(obj.Pos()).Filename

		file, pkg, err := g.ws.FindFile(path)
		if err == nil && strings.TrimSuffix(obj.Pkg().Path(), "_test") == packagePathToImportPath(g.ws, pkg.Path) {
			g.parser.EnsureTypeChecked(g.ws, pkg)

			return pkg, file, nil
		}

		mod := analysis.GoModFile(filepath.Dir(path))
		if mod != "" && mod != analysis.GoModFile(g.ws.RootPath) {
			return nil, nil, refuseGenerating("%s is declared in another module, that of %s: code is written within one module", obj.Name(), mod)
		}
	}

	return nil, nil, refuseGenerating("%s is not declared in the workspace", obj.Name())
}
