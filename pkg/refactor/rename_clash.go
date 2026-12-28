package refactor

// What a new name would mean where it is put, for the renames of package-level
// names. rename_local_configs.go has the rules for locals.

import (
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/types"
)

// refusal builds the error for a new name that clashes at a place.
type refusal func(at token.Pos, format string, args ...any) error

func clashAt(ws *types.Workspace, name, newName string) refusal {
	return func(at token.Pos, format string, args ...any) error {
		return &types.RefactorError{
			Type: types.NameConflict,
			Message: fmt.Sprintf("cannot rename %s to %s: ", name, newName) +
				fmt.Sprintf(format, args...) + " (" + relPos(ws, at) + ")",
		}
	}
}

// packageName is a rename of a package-level name.
type packageName struct {
	ws      *types.Workspace
	symbol  *types.Symbol
	newName string
	pkg     *types.Package // of the symbol's folder
	// files are those that share the package scope of the symbol: an external
	// test package has its own.
	files []*types.File
}

// checkNewNameOf refuses newName for the symbol. A method is checked by the
// method rename.
func checkNewNameOf(ws *types.Workspace, symbol *types.Symbol, refs []*types.Reference, newName string) error {
	if symbol.Kind == types.MethodSymbol {
		return nil
	}

	return checkPackageName(ws, symbol, refs, newName)
}

// checkPackageName refuses newName for the package-level symbol when Go would
// not take it there, or would read it as another name somewhere.
func checkPackageName(ws *types.Workspace, symbol *types.Symbol, refs []*types.Reference, newName string) error {
	pkg := findPackageForFile(ws, symbol.File)
	if pkg == nil {
		return nil
	}

	decl := findFileByPath(pkg, symbol.File)
	if decl == nil || decl.AST == nil {
		return nil
	}

	if newName == "init" {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: fmt.Sprintf("cannot rename %s to init: only a package initializer may be called that", symbol.Name),
		}
	}

	r := &packageName{ws: ws, symbol: symbol, newName: newName, pkg: pkg, files: filesOfClause(pkg, decl.AST.Name.Name)}

	at := packageDecl(r.files, newName)
	if at.IsValid() {
		return &types.RefactorError{
			Type:    types.NameConflict,
			Message: fmt.Sprintf("name conflict: symbol %s already exists in package %s (%s)", newName, pkg.Path, relPos(ws, at)),
			File:    symbol.File,
		}
	}

	err := r.checkFiles()
	if err != nil {
		return err
	}

	importers, err := r.checkDotImporters(decl)
	if err != nil {
		return err
	}

	return r.checkUses(refs, slices.Concat(r.files, importers))
}

// checkFiles refuses a new name that a file of the package imports, or that the
// package uses for a builtin, which the renamed name would take over.
func (r *packageName) checkFiles() error {
	refuse := clashAt(r.ws, r.symbol.Name, r.newName)

	for _, file := range r.files {
		info := analysisInfo(r.ws, file)
		if info == nil {
			continue
		}

		imported := info.Scopes[file.AST].Lookup(r.newName)
		if imported != nil {
			return refuse(imported.Pos(), "%s is already declared by an import", r.newName)
		}

		var err error

		ast.Inspect(file.AST, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if ok && id.Name == r.newName {
				obj := info.Uses[id]
				if obj != nil && obj.Parent() == gotypes.Universe {
					err = refuse(id.Pos(), "%s at %s would refer to the renamed %s", r.newName, relPos(r.ws, id.Pos()), r.symbol.Name)
				}
			}

			return err == nil
		})

		if err != nil {
			return err
		}
	}

	return nil
}

// checkDotImporters returns the files that dot-import the symbol's package, and
// refuses a new name that one of them or its package already has.
func (r *packageName) checkDotImporters(decl *types.File) ([]*types.File, error) {
	clause := decl.AST.Name.Name
	if clause != r.pkg.Name && strings.HasSuffix(clause, "_test") {
		return nil, nil // nothing imports an external test package
	}

	var importers []*types.File

	for _, key := range slices.Sorted(maps.Keys(r.ws.Packages)) {
		other := r.ws.Packages[key]
		// Only the external tests of its folder see what a test file declares.
		if strings.HasSuffix(r.symbol.File, "_test.go") && other != r.pkg {
			continue
		}

		for _, file := range slices.Concat(sortedByName(other.Files), sortedByName(other.TestFiles)) {
			if !dotImports(file, r.pkg.ImportPath) {
				continue
			}

			importers = append(importers, file)

			if !token.IsExported(r.newName) {
				continue
			}

			at := packageDecl(filesOfClause(other, file.AST.Name.Name), r.newName)

			info := analysisInfo(r.ws, file)
			if !at.IsValid() && info != nil {
				obj := info.Scopes[file.AST].Lookup(r.newName)
				if obj != nil {
					at = obj.Pos()
				}
			}

			if at.IsValid() {
				return nil, clashAt(r.ws, r.symbol.Name, r.newName)(at, "a package that dot-imports it declares %s", r.newName)
			}
		}
	}

	return importers, nil
}

// checkUses refuses a new name that, at an unqualified use in files, refers to
// a declaration below package scope, which would take the use.
func (r *packageName) checkUses(refs []*types.Reference, files []*types.File) error {
	used := make(map[string]map[int]bool)

	for _, ref := range refs {
		if used[ref.File] == nil {
			used[ref.File] = make(map[int]bool)
		}

		used[ref.File][ref.Offset] = true
	}

	for _, file := range files {
		info := analysisInfo(r.ws, file)
		if info == nil || used[file.Path] == nil {
			continue
		}

		f := &localFile{ws: r.ws, path: file.Path, ast: file.AST, info: info}
		f.collectIdents()

		outer := info.Scopes[file.AST].Parent()

		for _, n := range f.names {
			at := r.ws.FileSet.Position(n.id.Pos())
			if n.selected || !used[file.Path][at.Offset] {
				continue
			}

			obj := hiding(n.scope, n.id.Pos(), r.newName, outer)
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
					r.symbol.Name, r.newName, relToRoot(r.ws, file.Path), at.Line, r.newName, kind, relPos(r.ws, obj.Pos())),
				File: file.Path,
			}
		}
	}

	return nil
}

// analysisInfo returns the type information that covers file, or nil.
func analysisInfo(ws *types.Workspace, file *types.File) *gotypes.Info {
	pkg := findPackageForFile(ws, file.Path)
	if pkg == nil || pkg.TypesInfo == nil || file.AST == nil || pkg.TypesInfo.Scopes[file.AST] == nil {
		return nil
	}

	return pkg.TypesInfo
}

func sortedByName(files map[string]*types.File) []*types.File {
	out := make([]*types.File, 0, len(files))
	for _, name := range slices.Sorted(maps.Keys(files)) {
		out = append(out, files[name])
	}

	return out
}

// filesOfClause returns the files of pkg whose package clause is clause.
func filesOfClause(pkg *types.Package, clause string) []*types.File {
	return slices.DeleteFunc(slices.Concat(sortedByName(pkg.Files), sortedByName(pkg.TestFiles)), func(f *types.File) bool {
		return f.AST == nil || f.AST.Name.Name != clause
	})
}

// packageDecl returns where one of files declares name at package level.
func packageDecl(files []*types.File, name string) token.Pos {
	for _, file := range files {
		for _, decl := range file.AST.Decls {
			var names []*ast.Ident

			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					names = []*ast.Ident{d.Name}
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						names = append(names, s.Name)
					case *ast.ValueSpec:
						names = append(names, s.Names...)
					}
				}
			}

			for _, id := range names {
				if id.Name == name {
					return id.Pos()
				}
			}
		}
	}

	return token.NoPos
}

// dotImports reports whether file dot-imports importPath.
func dotImports(file *types.File, importPath string) bool {
	return file.AST != nil && slices.ContainsFunc(file.AST.Imports, func(spec *ast.ImportSpec) bool {
		return spec.Name != nil && spec.Name.Name == "." && strings.Trim(spec.Path.Value, "`\"") == importPath
	})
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
