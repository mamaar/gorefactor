package refactor

import (
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"iter"
	"strconv"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// label names the field in messages.
func (op *RenameFieldOperation) label() string {
	if op.Request.TypeName == "" {
		return op.Request.FieldName
	}

	return op.Request.TypeName + "." + op.Request.FieldName
}

// declarationPos returns where the requested field is declared in ws.
func (op *RenameFieldOperation) declarationPos(ws *types.Workspace) (token.Pos, error) {
	notFound := &types.RefactorError{Type: types.SymbolNotFound, Message: "field " + op.label() + " not found"}

	if op.Request.TypeName != "" {
		pkg, err := op.findOwningPackage(ws)
		if err != nil {
			return token.NoPos, err
		}

		sym := op.fieldSymbol(pkg)
		if sym == nil {
			return token.NoPos, notFound
		}

		return sym.Position, nil
	}

	file, _, err := ws.FindFile(op.Request.File)
	if err != nil || file.AST == nil {
		return token.NoPos, notFound
	}

	tok := ws.FileSet.File(file.AST.FileStart)
	if op.Request.Offset > tok.Size() {
		return token.NoPos, notFound
	}

	return tok.Pos(op.Request.Offset), nil
}

// linkedFields returns the requested field and those that must be renamed with
// it, having checked that the new name is free for all of them.
func (op *RenameFieldOperation) linkedFields(ws *types.Workspace) ([]*gotypes.Var, error) {
	if op.linked != nil {
		return op.linked, nil
	}

	pos, err := op.declarationPos(ws)
	if err != nil {
		return nil, err
	}

	var field *gotypes.Var

	for id, obj := range fileIdents(ws, func(info *gotypes.Info) map[*ast.Ident]gotypes.Object { return info.Defs }) {
		v, ok := obj.(*gotypes.Var)
		if ok && v.IsField() && id.Pos() == pos {
			field = v
			break
		}
	}

	if field == nil {
		return nil, &types.RefactorError{
			Type: types.InvalidOperation,
			Message: fmt.Sprintf("cannot safely find references to field %q: type information for its file is unavailable; "+
				"field renames require a fully type-checked workspace", op.Request.FieldName),
		}
	}

	read := op.links
	if read == nil {
		read = analysis.LinkFields
	}

	links := read(ws)

	linked := links.Linked(field)

	err = op.checkLinked(ws, linked)
	if err != nil {
		return nil, err
	}

	op.linked = linked

	return linked, nil
}

// checkLinked refuses fields that are outside the workspace, and a new name
// that clashes where one of them is.
func (op *RenameFieldOperation) checkLinked(ws *types.Workspace, linked []*gotypes.Var) error {
	refuse := clashAt(ws, op.label(), op.Request.NewFieldName)
	declared := make(map[token.Pos]gotypes.Object, len(linked))

	for _, f := range linked {
		declared[f.Pos()] = f

		_, _, err := ws.FindFile(ws.FileSet.Position(f.Pos()).Filename)
		if err != nil {
			return refuse(f.Pos(), "values pass between the struct and one outside the workspace, which cannot be changed")
		}
	}

	return checkMemberName(ws, declared, op.Request.NewFieldName, refuse)
}

// fileIdents yields the identifiers of one map of the type information of ws.
func fileIdents(ws *types.Workspace, of func(*gotypes.Info) map[*ast.Ident]gotypes.Object) iter.Seq2[*ast.Ident, gotypes.Object] {
	return func(yield func(*ast.Ident, gotypes.Object) bool) {
		for _, pkg := range ws.Packages {
			for _, info := range []*gotypes.Info{pkg.TypesInfo, pkg.ExternalTestTypesInfo} {
				if info == nil {
					continue
				}

				for id, obj := range of(info) {
					if !yield(id, obj) {
						return
					}
				}
			}
		}
	}
}

// fieldIdents yields every identifier that declares or uses one of the fields
// declared at the positions of declared.
func fieldIdents(ws *types.Workspace, declared map[token.Pos]*gotypes.Var) iter.Seq2[*ast.Ident, *gotypes.Var] {
	return func(yield func(*ast.Ident, *gotypes.Var) bool) {
		for _, of := range []func(*gotypes.Info) map[*ast.Ident]gotypes.Object{
			func(info *gotypes.Info) map[*ast.Ident]gotypes.Object { return info.Defs },
			func(info *gotypes.Info) map[*ast.Ident]gotypes.Object { return info.Uses },
		} {
			for id, obj := range fileIdents(ws, of) {
				v, ok := obj.(*gotypes.Var)
				// An embedded field is written as its type.
				if !ok || !v.IsField() || v.Embedded() {
					continue
				}

				field := declared[v.Origin().Pos()]
				if field != nil && !yield(id, field) {
					return
				}
			}
		}
	}
}

// placeKey names a field that no package-level type declares, by where it is.
func placeKey(file string, offset int, name string) types.SymbolKey {
	return types.SymbolKey{PkgPath: file, Recv: "#" + strconv.Itoa(offset), Name: name}
}

// placeOf returns the file and offset of a placeKey.
func placeOf(key types.SymbolKey) (file string, offset int, ok bool) {
	number, ok := strings.CutPrefix(key.Recv, "#")
	if !ok {
		return "", 0, false
	}

	offset, err := strconv.Atoi(number)

	return key.PkgPath, offset, err == nil
}

// sharedFieldKeys returns the keys by which the other build configurations find fields.
func sharedFieldKeys(ws *types.Workspace, fields []*gotypes.Var) types.SymbolKeySet {
	named := make(map[token.Pos]*types.Symbol)

	for _, pkg := range ws.Packages {
		if pkg.Symbols == nil {
			continue
		}

		for _, group := range pkg.Symbols.Fields {
			for _, sym := range group {
				named[sym.Position] = sym
			}
		}
	}

	keys := make(types.SymbolKeySet)

	for _, f := range fields {
		sym := named[f.Pos()]
		if sym != nil {
			addSymbolKey(keys, sym)
			continue
		}

		at := ws.FileSet.Position(f.Pos())
		keys[placeKey(at.Filename, at.Offset, f.Name())] = struct{}{}
	}

	return keys
}
