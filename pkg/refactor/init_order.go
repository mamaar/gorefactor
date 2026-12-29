package refactor

import (
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"maps"
	"path/filepath"
	"slices"

	"github.com/mamaar/gorefactor/pkg/types"
)

// InitOrderObstacle explains why the program may do something else when the
// variables among names, declared in the file at path, are initialized at
// another time, or returns "".
func (e *DefaultEngine) InitOrderObstacle(ws *types.Workspace, path string, names []string) (string, error) {
	source, pkg, err := ws.FindFile(path)
	if err != nil {
		return "", fmt.Errorf("check the initializers: %w", err)
	}

	moved := slices.DeleteFunc(packageVars(source), func(v *ast.ValueSpec) bool {
		return !slices.ContainsFunc(v.Names, func(id *ast.Ident) bool { return id.Name != "_" && slices.Contains(names, id.Name) })
	})
	if len(moved) == 0 {
		return "", nil
	}

	eval, err := newEvaluator(ws, path, e.parserFor(ws))
	if err != nil {
		return "", err
	}

	at := func(n ast.Node) string {
		pos := ws.FileSet.Position(n.Pos())
		return fmt.Sprintf("%s:%d", filepath.Base(pos.Filename), pos.Line)
	}

	movedVars := make(map[gotypes.Object]bool)

	for _, spec := range moved {
		for _, id := range spec.Names {
			movedVars[eval.info.Defs[id]] = true
		}

		for _, value := range spec.Values {
			if call := eval.firstRun(value); call != nil {
				return fmt.Sprintf("%s may do something when %s is initialized at %s", eval.text(call), spec.Names[0].Name, at(spec)), nil
			}

			if eval.readsShared(value) {
				return fmt.Sprintf("%s is initialized at %s from %s, which may differ at another time",
					spec.Names[0].Name, at(spec), eval.text(value)), nil
			}
		}
	}

	// An initializer that does something runs once what it uses is ready, so
	// moving that changes what runs before it.
	var vars []*ast.ValueSpec

	for _, path := range slices.Sorted(maps.Keys(pkg.Files)) {
		vars = append(vars, packageVars(pkg.Files[path])...)
	}

	if !slices.ContainsFunc(vars, func(v *ast.ValueSpec) bool {
		return slices.ContainsFunc(v.Values, func(x ast.Expr) bool { return eval.firstRun(x) != nil })
	}) {
		return "", nil
	}

	uses := eval.dependencies(pkg, vars)

	for _, spec := range vars {
		if slices.Contains(moved, spec) {
			continue
		}

		for _, id := range spec.Names {
			if used := reaches(uses, eval.info.Defs[id], movedVars); used != nil {
				return fmt.Sprintf("%s at %s is initialized after %s, and initializers that do something run in that order",
					id.Name, at(spec), used.Name()), nil
			}
		}
	}

	return "", nil
}

// packageVars returns the specs of the package variables that file declares.
func packageVars(file *types.File) []*ast.ValueSpec {
	var out []*ast.ValueSpec

	if file.AST == nil {
		return nil
	}

	for _, d := range file.AST.Decls {
		gen, ok := d.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}

		for _, spec := range gen.Specs {
			out = append(out, spec.(*ast.ValueSpec))
		}
	}

	return out
}

// dependencies maps the variables of vars and the functions of pkg to what
// their initializers and bodies name.
func (e *evaluator) dependencies(pkg *types.Package, vars []*ast.ValueSpec) map[gotypes.Object][]gotypes.Object {
	uses := make(map[gotypes.Object][]gotypes.Object)

	add := func(of *ast.Ident, n ast.Node) {
		from := e.info.Defs[of]

		ast.Inspect(n, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}

			switch obj := e.info.Uses[id].(type) {
			case *gotypes.Func:
				uses[from] = append(uses[from], obj.Origin())
			case *gotypes.Var:
				uses[from] = append(uses[from], obj)
			}

			return true
		})
	}

	for _, spec := range vars {
		for _, id := range spec.Names {
			for _, value := range spec.Values {
				add(id, value)
			}
		}
	}

	for _, file := range pkg.Files {
		if file.AST == nil {
			continue
		}

		for _, d := range file.AST.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				add(fn.Name, fn.Body)
			}
		}
	}

	return uses
}

// reaches returns the first of targets that from uses, itself or through what
// it uses, or nil.
func reaches(uses map[gotypes.Object][]gotypes.Object, from gotypes.Object, targets map[gotypes.Object]bool) gotypes.Object {
	seen := map[gotypes.Object]bool{from: true}

	for next := []gotypes.Object{from}; len(next) > 0; {
		obj := next[len(next)-1]
		next = next[:len(next)-1]

		for _, used := range uses[obj] {
			if targets[used] {
				return used
			}

			if !seen[used] {
				seen[used] = true
				next = append(next, used)
			}
		}
	}

	return nil
}
