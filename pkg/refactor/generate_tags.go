package refactor

import (
	"go/ast"
	"go/token"
	"reflect"
	"slices"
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

	if add && len(g.changes) > 0 {
		err := refuseTags(ws.FileSet, file.AST, g.changes, from, to)
		if err != nil {
			return nil, err
		}
	}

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
	_, reached := taggedStruct(fset, file, from, to)

	var changes []types.Change

	for _, field := range reached {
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

// taggedStruct returns the innermost struct at the offsets from and to, and
// those of its fields that a change of tags there is for.
func taggedStruct(fset *token.FileSet, file *ast.File, from, to int) (structure *ast.StructType, reached []*ast.Field) {
	offset := func(p token.Pos) int { return fset.Position(p).Offset }
	holds := func(n ast.Node) bool { return offset(n.Pos()) <= from && to <= offset(n.End()) }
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
		return nil, nil
	}

	for _, field := range structure.Fields.List {
		if all || offset(field.End()) >= from && to >= offset(field.Pos()) {
			reached = append(reached, field)
		}
	}

	return structure, reached
}

// jsonName returns the name that the tag of field gives it, empty when it
// gives none, and whether it has a json tag.
func jsonName(field *ast.Field) (name string, tagged bool) {
	if field.Tag == nil {
		return "", false
	}

	value, err := strconv.Unquote(field.Tag.Value)
	if err != nil {
		return "", false
	}

	tag, tagged := reflect.StructTag(value).Lookup("json")
	if tag == "-" {
		return "-", true
	}

	name, _, _ = strings.Cut(tag, ",")

	return name, tagged
}

// refuseTags refuses the tags that changes add when a field that is reached
// cannot get one of its own, or when two fields would have one name, which
// encoding/json then leaves out both.
func refuseTags(fset *token.FileSet, file *ast.File, changes []types.Change, from, to int) error {
	structure, reached := taggedStruct(fset, file, from, to)

	for _, field := range reached {
		_, tagged := jsonName(field)
		if !tagged && len(field.Names) > 1 && slices.ContainsFunc(field.Names, (*ast.Ident).IsExported) {
			return refuseGenerating("%s and %s share a tag: declare each on a line of its own", field.Names[0].Name, field.Names[1].Name)
		}
	}

	type named struct {
		field string
		added bool
	}

	taken := map[string]named{}

	for _, field := range structure.Fields.List {
		given, tagged := jsonName(field)
		added := slices.ContainsFunc(changes, func(c types.Change) bool {
			return fset.Position(field.Pos()).Offset <= c.Start && c.Start <= fset.Position(field.End()).Offset
		})

		for _, id := range field.Names {
			if !id.IsExported() || given == "-" {
				continue
			}

			name := id.Name

			switch {
			case added:
				name = snakeCase(id.Name)
			case tagged && given != "":
				name = given
			}

			other, clash := taken[name]
			if clash && (added || other.added) {
				return refuseGenerating("%s and %s would both be %q in json", other.field, id.Name, name)
			}

			taken[name] = named{id.Name, added}
		}
	}

	return nil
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
