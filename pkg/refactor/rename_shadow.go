package refactor

import (
	"fmt"
	"go/token"
	gotypes "go/types"
	"path/filepath"
	"strings"

	"github.com/mamaar/gorefactor/pkg/types"
)

// checkShadowedAtReferences refuses a rename when, at an unqualified
// reference, newName resolves to a declaration below package scope that the
// rename would capture the reference with, and when a package that dot-imports
// the symbol's already declares newName.
func checkShadowedAtReferences(ws *types.Workspace, symbol *types.Symbol, refs []*types.Reference, newName string) error {
	pkg := findPackageForFile(ws, symbol.File)
	if pkg == nil || pkg.TypesPkg == nil {
		return nil
	}

	for _, other := range ws.Packages {
		if other.TypesPkg == nil || !dotImports(other, pkg.ImportPath) {
			continue
		}

		obj := other.TypesPkg.Scope().Lookup(newName)
		if obj != nil {
			return &types.RefactorError{
				Type: types.NameConflict,
				Message: fmt.Sprintf("cannot rename %s to %s: a package that dot-imports it declares %s (%s)",
					symbol.Name, newName, newName, relPos(ws, obj.Pos())),
			}
		}
	}

	for _, ref := range refs {
		in := findPackageForFile(ws, ref.File)
		if in == nil || in.TypesPkg == nil || in != pkg && !dotImports(in, pkg.ImportPath) {
			continue
		}

		scope := in.TypesPkg.Scope().Innermost(ref.Position)
		if scope == nil {
			continue
		}

		obj := hiding(scope, ref.Position, newName, in.TypesPkg.Scope())
		if obj == nil {
			continue
		}

		kind := "a local declaration"

		_, ok := obj.(*gotypes.PkgName)
		if ok {
			kind = "an import"
		}

		return &types.RefactorError{
			Type: types.NameConflict,
			Message: fmt.Sprintf("cannot rename %s to %s: at %s:%d the name %s refers to %s (%s)",
				symbol.Name, newName, relToRoot(ws, ref.File), ref.Line, newName, kind, relPos(ws, obj.Pos())),
			File: ref.File,
		}
	}

	return nil
}

// dotImports reports whether a file of pkg dot-imports importPath.
func dotImports(pkg *types.Package, importPath string) bool {
	for _, group := range []map[string]*types.File{pkg.Files, pkg.TestFiles} {
		for _, file := range group {
			if file.AST == nil {
				continue
			}

			for _, spec := range file.AST.Imports {
				if spec.Name != nil && spec.Name.Name == "." && strings.Trim(spec.Path.Value, "`\"") == importPath {
					return true
				}
			}
		}
	}

	return false
}

// hiding returns what name refers to at pos, looked up from scope, when that is
// declared below outer: it would hide a declaration of name made in outer.
func hiding(scope *gotypes.Scope, pos token.Pos, name string, outer *gotypes.Scope) gotypes.Object {
	declaredIn, obj := scope.LookupParent(name, pos)
	if declaredIn == outer || !encloses(outer, declaredIn) {
		return nil
	}

	return obj
}

// encloses reports whether inner is outer or lies within it.
func encloses(outer, inner *gotypes.Scope) bool {
	for ; inner != nil; inner = inner.Parent() {
		if inner == outer {
			return true
		}
	}

	return false
}

// relPos formats pos as root-relative file:line.
func relPos(ws *types.Workspace, pos token.Pos) string {
	p := ws.FileSet.Position(pos)
	return fmt.Sprintf("%s:%d", relToRoot(ws, p.Filename), p.Line)
}

func relToRoot(ws *types.Workspace, path string) string {
	rel, err := filepath.Rel(ws.RootPath, path)
	if err == nil {
		return filepath.ToSlash(rel)
	}

	return path
}
