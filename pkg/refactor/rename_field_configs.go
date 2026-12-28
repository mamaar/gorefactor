package refactor

import (
	"fmt"
	"path/filepath"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// renameFieldPlanner plans rename_field in one view.
type renameFieldPlanner struct {
	viewIndexes
	engine *DefaultEngine
	req    types.RenameFieldRequest
	links  map[*types.Workspace]*analysis.FieldLinks
}

func (p *renameFieldPlanner) planIn(v *analysis.View, linked types.SymbolKeySet) (configResult, error) {
	return planRenameView(&p.viewIndexes, p, v, linked)
}

func (p *renameFieldPlanner) oldName() string { return p.req.FieldName }

func (p *renameFieldPlanner) label() string { return "rename field" }

func (p *renameFieldPlanner) planWorkspace(ws *types.Workspace, idx *analysis.ReferenceIndex, linked types.SymbolKeySet) (types.SymbolKeySet, *types.RefactoringPlan, error) {
	return planMemberRenames(ws, idx, p, linked)
}

func (p *renameFieldPlanner) requestedOp(*analysis.ReferenceIndex) memberRename {
	return p.operation(p.req)
}

// linkedOp returns the operation renaming the field key names, or nil when
// key is not a field of the requested name or ws has no such package.
func (p *renameFieldPlanner) linkedOp(ws *types.Workspace, _ *analysis.ReferenceIndex, key types.SymbolKey) memberRename {
	if key.Name != p.req.FieldName {
		return nil
	}

	req := p.req

	file, offset, atPlace := placeOf(key)
	if atPlace {
		req.TypeName, req.PackagePath, req.File, req.Offset = "", "", file, offset

		return p.operation(req)
	}

	pkg := resolveSymbolPackage(ws, &types.Symbol{Package: key.PkgPath})
	if pkg == nil || key.Recv == "" {
		return nil
	}

	req.TypeName, req.PackagePath = key.Recv, pkg.Path

	return p.operation(req)
}

// linksOf returns the field links of ws, read once.
func (p *renameFieldPlanner) linksOf(ws *types.Workspace) *analysis.FieldLinks {
	if p.links == nil {
		p.links = make(map[*types.Workspace]*analysis.FieldLinks)
	}

	if p.links[ws] == nil {
		p.links[ws] = analysis.LinkFields(ws)
	}

	return p.links[ws]
}

func (p *renameFieldPlanner) operation(req types.RenameFieldRequest) *RenameFieldOperation {
	op := &RenameFieldOperation{Request: req, links: p.linksOf}
	if p.engine.config != nil {
		op.AllowBreaking = p.engine.config.AllowBreaking
	}

	return op
}

// validateIn validates the rename and returns the keys of the fields it renames.
func (op *RenameFieldOperation) validateIn(ws *types.Workspace) (types.SymbolKeySet, error) {
	err := op.Validate(ws)
	if err != nil {
		return nil, err
	}

	linked, err := op.linkedFields(ws)
	if err != nil {
		return nil, err
	}

	return sharedFieldKeys(ws, linked), nil
}

// refuseIn refuses the rename when an identifier named like the field is left
// unresolved in a file of v with a type error and could use a renamed field.
func (p *renameFieldPlanner) refuseIn(v *analysis.View, renamed types.SymbolKeySet) error {
	return refuseUnresolvedMembers(v, renamed, "field", p.req.TypeName, p.req.FieldName)
}

// refuseUnresolvedMembers refuses the rename of the members in renamed when an
// identifier named name is left unresolved in a file of v with a type error and
// could use one of them. kind is "field" or "method".
func refuseUnresolvedMembers(v *analysis.View, renamed types.SymbolKeySet, kind, typeName, name string) error {
	var blockers []types.Blocker

	reach := analysis.NewImportReach(v)

	for _, m := range unresolvedMentions(v, map[string]bool{name: true}) {
		for key := range renamed {
			key, declDir, ok := memberHome(v.Workspace, key)
			if !ok || !mayUse(reach, filepath.Dir(m.File), m.file.AST, key, declDir) {
				continue
			}

			b := m.blocker()
			b.Configs = []string{v.Config.String()}
			blockers = append(blockers, b)

			break
		}
	}

	if len(blockers) == 0 {
		return nil
	}

	// The first line names a place, for those who see no more.
	return &types.RefactorError{
		Type: types.InvalidOperation,
		Message: fmt.Sprintf("cannot rename %s %s.%s: fix the type errors at %s:%d first, as %d use(s) could not be resolved "+
			"and renaming could leave them uncompilable:%s",
			kind, typeName, name, relToRoot(v.Workspace, blockers[0].File), blockers[0].Line, len(blockers), blockerNotes(blockers)),
	}
}

// memberHome returns the folder that declares the member key names, and key
// with the import path there.
func memberHome(ws *types.Workspace, key types.SymbolKey) (types.SymbolKey, string, bool) {
	file, _, atPlace := placeOf(key)
	if atPlace {
		dir := filepath.Dir(file)
		key.PkgPath = analysis.ComputeImportPath(ws, dir)

		return key, dir, true
	}

	sym := symbolForKey(ws, key)
	if sym == nil {
		return key, "", false
	}

	return key, filepath.Dir(sym.File), true
}
