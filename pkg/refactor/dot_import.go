package refactor

import (
	"fmt"
	"go/ast"
	gotypes "go/types"
	"path/filepath"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// EliminateDotImport removes the dot of the import at offset of the file at
// path and qualifies what the file uses through it.
func (e *DefaultEngine) EliminateDotImport(ws *types.Workspace, path string, offset int) (*types.RefactoringPlan, error) {
	g := e.generator(ws)

	ev, found, err := g.at(path, offset)
	if err != nil {
		return nil, err
	}

	spec, _, ok := last[*ast.ImportSpec](found)
	if !ok || spec.Name == nil || spec.Name.Name != "." {
		return nil, refuseGenerating("there is no dot import here")
	}

	pkgName, ok := ev.info.Defs[spec.Name].(*gotypes.PkgName)
	if !ok {
		pkgName, ok = ev.info.Implicits[spec].(*gotypes.PkgName)
	}

	if !ok {
		return nil, refuseGenerating("the import %s is not known: does the code compile?", spec.Path.Value)
	}

	imported := pkgName.Imported()
	name := imported.Name()

	// Other build configurations may declare what the default one does not.
	declared := g.declaredInFolder(e.WorkspaceSet().Sources(), ev.file)
	if at, taken := declared[name]; taken {
		return nil, refuseGenerating("the name %s is already taken at %s", name, at)
	}

	// Another import of the name takes it too.
	if ev.lookup(name, ev.file.AST.Name.Pos()) != nil {
		return nil, refuseGenerating("the name %s is already taken in this file or package", name)
	}

	start, end := g.offset(spec.Name.Pos()), g.offset(spec.Path.Pos())
	g.changes = append(g.changes, types.Change{
		File: ev.file.Path, Start: start, End: end, OldText: string(ev.file.OriginalContent[start:end]),
		Description: "Import " + name + " by name",
	})

	selectors := make(map[*ast.Ident]bool)

	for c := range ev.root.Preorder((*ast.SelectorExpr)(nil), (*ast.Ident)(nil)) {
		switch n := c.Node().(type) {
		case *ast.SelectorExpr:
			selectors[n.Sel] = true
		case *ast.Ident:
			obj := ev.info.Uses[n]
			if selectors[n] || obj == nil || obj.Pkg() != imported || obj.Parent() != imported.Scope() {
				continue
			}

			if ev.lookup(name, n.Pos()) != nil {
				return nil, refuseGenerating("the name %s means something else at line %d", name, ev.line(n.Pos()))
			}

			if at, taken := declared[n.Name]; taken {
				return nil, refuseGenerating("%s is declared at %s, so %s.%s would not be the same under every build configuration", n.Name, at, name, n.Name)
			}

			g.insert(ev.file, g.offset(n.Pos()), name+".", "Qualify "+n.Name)
		}
	}

	return g.plan("eliminating the dot import")
}

// declaredInFolder returns where each package-level name of the package of file
// is declared, in any file of its folder.
func (g *generator) declaredInFolder(sources *analysis.SourceTree, file *types.File) map[string]string {
	out := make(map[string]string)

	for _, f := range sources.Dir(filepath.Dir(file.Path)) {
		if f.AST == nil || f.AST.Name.Name != file.AST.Name.Name {
			continue
		}

		add := func(id *ast.Ident) {
			out[id.Name] = fmt.Sprintf("%s:%d", f.Name, g.ws.FileSet.Position(id.Pos()).Line)
		}

		for _, d := range f.AST.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					add(d.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					for _, id := range specNames(spec) {
						add(id)
					}
				}
			}
		}
	}

	return out
}
