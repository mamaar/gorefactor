package refactor

import (
	"go/ast"
	gotypes "go/types"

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

	// Another import of the name, or a declaration of the package, takes it.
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

			g.insert(ev.file, g.offset(n.Pos()), name+".", "Qualify "+n.Name)
		}
	}

	return g.plan("eliminating the dot import")
}
