package refactor

import (
	"go/ast"
	"go/token"
	"reflect"
	"strconv"
	"strings"
	"unicode"

	"github.com/mamaar/gorefactor/pkg/types"
)

// ChangeStructTags gives the fields between the offsets from and to of the file
// at path a json tag, or with add unset takes their tags away. See
// StructTagChanges.
func (e *DefaultEngine) ChangeStructTags(ws *types.Workspace, path string, from, to int, add bool) (*types.RefactoringPlan, error) {
	file, pkg, err := ws.FindFile(path)
	if err != nil {
		return nil, err
	}

	g := e.generator(ws)
	g.changes = StructTagChanges(ws.FileSet, file.AST, path, file.OriginalContent, from, to, add)

	return g.planForType("changing the struct tags", pkg)
}

// StructTagChanges returns the changes of the tags of the innermost struct at
// the offsets from and to: of all its fields when the offsets are on the name
// of its type, and else of the fields they reach. It reads the syntax alone.
// With add, the exported fields without a json tag get one, named in snake case.
func StructTagChanges(
	fset *token.FileSet, file *ast.File, path string, content []byte, from, to int, add bool,
) []types.Change {
	offset := func(p token.Pos) int { return fset.Position(p).Offset }
	holds := func(n ast.Node) bool { return offset(n.Pos()) <= from && to <= offset(n.End()) }

	var structure *ast.StructType

	all := false

	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.TypeSpec:
			if s, ok := n.Type.(*ast.StructType); ok && holds(n.Name) {
				structure, all = s, true
			}
		case *ast.StructType:
			if holds(n) {
				structure, all = n, false
			}
		}

		return true
	})

	if structure == nil {
		return nil
	}

	var changes []types.Change

	for _, field := range structure.Fields.List {
		if !all && (offset(field.End()) < from || to < offset(field.Pos())) {
			continue
		}

		change := types.Change{File: path}

		switch {
		case !add && field.Tag != nil:
			change.Start, change.End = offset(field.Type.End()), offset(field.Tag.End())
			change.Description = "Remove struct tag"
		case add && len(field.Names) == 1 && field.Names[0].IsExported():
			key := `json:"` + snakeCase(field.Names[0].Name) + `"`
			change.Description = "Add struct tag"

			if field.Tag == nil {
				change.Start = offset(field.Type.End())
				change.NewText = " `" + key + "`"
			} else {
				value, err := strconv.Unquote(field.Tag.Value)
				_, tagged := reflect.StructTag(value).Lookup("json")

				if err != nil || tagged || !strings.HasPrefix(field.Tag.Value, "`") {
					continue
				}

				change.Start = offset(field.Tag.End()) - 1
				change.NewText = " " + key
			}

			change.End = change.Start
		default:
			continue
		}

		change.OldText = string(content[change.Start:change.End])
		changes = append(changes, change)
	}

	return changes
}

// snakeCase writes "HTTPServerID" as "http_server_id".
func snakeCase(name string) string {
	runes := []rune(name)

	var out strings.Builder

	for i, r := range runes {
		if i > 0 && unicode.IsUpper(r) && runes[i-1] != '_' &&
			(!unicode.IsUpper(runes[i-1]) || i+1 < len(runes) && unicode.IsLower(runes[i+1])) {
			out.WriteByte('_')
		}

		out.WriteRune(unicode.ToLower(r))
	}

	return out.String()
}
