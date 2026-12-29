package refactor

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// hiddenImport returns the first import that the move would add and an internal
// folder forbids, as the importing and the imported package, or "" twice.
func hiddenImport(
	ws *types.Workspace, moving []*movingSymbol, uses map[*movingSymbol]*movedUses, surviving []*types.Reference, target string,
) (importer, imported string) {
	to := packagePathToImportPath(ws, target)

	for _, m := range moving {
		needed := slices.Sorted(maps.Keys(uses[m].imports))
		if len(uses[m].leftBehind) > 0 {
			needed = append(needed, packagePathToImportPath(ws, m.pkg.Path))
		}

		for _, p := range needed {
			if p != to && !visible(to, p) {
				return to, p
			}
		}
	}

	for _, ref := range surviving {
		dir := filepath.Dir(ref.File)
		from := packagePathToImportPath(ws, dir)

		if dir != target && !visible(from, to) {
			return from, to
		}
	}

	return "", ""
}

func checkInternal(
	ws *types.Workspace, moving []*movingSymbol, uses map[*movingSymbol]*movedUses, surviving []*types.Reference, target string,
) error {
	importer, imported := hiddenImport(ws, moving, uses, surviving, target)
	if importer == "" {
		return nil
	}

	return &groupMemberError{index: moving[0].owner, err: &types.RefactorError{
		Type:    types.VisibilityViolation,
		Message: fmt.Sprintf("moving %s would make %s import %s, which is internal to another folder", moving[0].name(), importer, imported),
	}}
}

// MoveTargets returns the names that a move of name out of the package in the
// folder from takes along, methods apart, and the folders of the packages of
// its module that could take them: those where the names are free and that the
// move would close no import cycle with, nor need a hidden internal package
// for. It refuses what can move nowhere.
func (e *DefaultEngine) MoveTargets(ws *types.Workspace, from, name string) (moved, targets []string, err error) {
	e.EnsureTypeChecked(ws)

	op := &MoveSymbolOperation{Request: types.MoveSymbolRequest{SymbolName: name, FromPackage: from}}

	_, err = op.movableSymbol(ws, types.QualifiedSymbol{Package: from, Name: name})
	if err != nil {
		return nil, nil, err
	}

	resolver := quietResolver(ws)

	moving, err := op.resolveMoving(ws, resolver)
	if err != nil {
		return nil, nil, err
	}

	err = op.checkGeneratedDeclarations(ws, moving)
	if err != nil {
		return nil, nil, err
	}

	references, refSource := op.findMovedReferences(moving, resolver)

	_, _, err = op.planSourceRemovals(moving)
	if err != nil {
		return nil, nil, err
	}

	err = op.checkForStrandedReferences(ws, moving)
	if err != nil {
		return nil, nil, err
	}

	for _, m := range moving {
		if m.typ == nil {
			moved = append(moved, m.sym.Name)
		}
	}

	uses := scanMovedUses(ws, moving)
	graph := analysis.ImportGraph(ws).Union()
	module := analysis.GoModFile(from)

	for _, dir := range slices.Sorted(maps.Keys(ws.Packages)) {
		pkg := ws.Packages[dir]
		if dir == from || len(pkg.Files) == 0 || pkg.Name == "main" || strings.HasSuffix(pkg.Name, "_test") ||
			analysis.GoModFile(dir) != module ||
			slices.ContainsFunc(moved, func(n string) bool { s, err := symbolIn(pkg, n); return s != nil || err != nil }) {
			continue
		}

		surviving := slices.DeleteFunc(slices.Clone(references), func(ref *types.Reference) bool {
			return movingAt(moving, ref.File, ref.Offset) != nil || refSource[ref].Path == dir
		})

		imports, importers := importsAndImporters(ws, moving, uses, surviving, dir)
		if importCycle(graph, dir, slices.Sorted(maps.Keys(imports)), slices.Sorted(maps.Keys(importers))) != nil {
			continue
		}

		if importer, _ := hiddenImport(ws, moving, uses, surviving, dir); importer == "" {
			targets = append(targets, dir)
		}
	}

	return moved, targets, nil
}
