package refactor

// What a new name would mean where it is put, for the renames of package-level
// names, fields and methods. rename_local_configs.go has the rules for locals.

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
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
// method rename, and a type also names the fields that embed it.
func checkNewNameOf(ws *types.Workspace, symbol *types.Symbol, refs []*types.Reference, newName string) error {
	if symbol.Kind == types.MethodSymbol {
		return nil
	}

	err := checkPackageName(ws, symbol, refs, newName)
	if err != nil || symbol.Kind != types.TypeSymbol {
		return err
	}

	return checkMemberName(ws, embeddedFields(ws, symbol.Position), newName, clashAt(ws, symbol.Name, newName))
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

// embeddedFields returns, by where they are declared, the fields that embed the
// type declared at pos, which are named after it.
func embeddedFields(ws *types.Workspace, pos token.Pos) map[token.Pos]gotypes.Object {
	fields := make(map[token.Pos]gotypes.Object)

	for _, obj := range fileIdents(ws, func(info *gotypes.Info) map[*ast.Ident]gotypes.Object { return info.Defs }) {
		v, ok := obj.(*gotypes.Var)
		if !ok || !v.Embedded() {
			continue
		}

		t := v.Type()

		ptr, ok := t.(*gotypes.Pointer)
		if ok {
			t = ptr.Elem()
		}

		named, ok := t.(interface{ Obj() *gotypes.TypeName })
		if ok && named.Obj().Pos() == pos {
			fields[v.Pos()] = v
		}
	}

	return fields
}

// declarationOf returns where the field or method obj is declared, apart from
// any instance of a generic type.
func declarationOf(obj gotypes.Object) token.Pos {
	switch o := obj.(type) {
	case *gotypes.Var:
		return o.Origin().Pos()
	case *gotypes.Func:
		return o.Origin().Pos()
	}

	return token.NoPos
}

// checkMemberName refuses newName for the fields or methods in renamed, which
// share a name and are keyed by where they are declared, when a type that has
// or embeds one already has newName, or a selector would change its meaning.
func checkMemberName(ws *types.Workspace, renamed map[token.Pos]gotypes.Object, newName string, refuse refusal) error {
	if len(renamed) == 0 {
		return nil
	}

	member := renamed[slices.Min(slices.Collect(maps.Keys(renamed)))]

	err := checkHolders(ws, renamed, member, newName, refuse)
	if err != nil {
		return err
	}

	return checkSelections(ws, renamed, member.Name(), newName, refuse)
}

// checkHolders looks newName up in every type that reaches a renamed member. A
// field hidden by a shallower newName of the embedding type changes nothing; a
// method does, as interfaces see it.
func checkHolders(
	ws *types.Workspace, renamed map[token.Pos]gotypes.Object, member gotypes.Object, newName string, refuse refusal,
) error {
	_, isMethod := member.(*gotypes.Func)

	type clash struct {
		at   token.Pos
		name string
	}

	var clashes []clash

	check := func(t gotypes.Type, at token.Pos, name string) {
		depth := memberDepth(t, renamed)
		if depth < 0 {
			return
		}

		found, index, _ := gotypes.LookupFieldOrMethod(t, true, member.Pkg(), newName)
		if (found != nil || index != nil) && (isMethod || depth == 0 || len(index)-1 >= depth) {
			clashes = append(clashes, clash{at, name})
		}
	}

	for _, pkg := range ws.Packages {
		if pkg.TypesInfo == nil {
			continue
		}

		for _, obj := range pkg.TypesInfo.Defs {
			tn, ok := obj.(*gotypes.TypeName)
			if ok {
				check(tn.Type(), tn.Pos(), tn.Name())
			}
		}

		for expr, tv := range pkg.TypesInfo.Types {
			switch expr.(type) {
			case *ast.StructType, *ast.InterfaceType:
				check(tv.Type, expr.Pos(), "a type")
			}
		}
	}

	if len(clashes) == 0 {
		return nil
	}

	// A named type says more than the literal it is written with, and the first
	// place is the same in every run.
	first := slices.MinFunc(clashes, func(a, b clash) int {
		return cmp.Or(cmp.Compare(boolRank(a.name == "a type"), boolRank(b.name == "a type")), cmp.Compare(a.at, b.at))
	})

	return refuse(first.at, "%s already has a field or method named %s", first.name, newName)
}

func boolRank(b bool) int {
	if b {
		return 1
	}

	return 0
}

// memberDepth returns at which depth of embedding t first has one of members,
// or -1.
func memberDepth(t gotypes.Type, members map[token.Pos]gotypes.Object) int {
	seen := make(map[gotypes.Type]bool)
	level := []gotypes.Type{t}

	for depth := 0; len(level) > 0; depth++ {
		var next []gotypes.Type

		for _, t := range level {
			t = gotypes.Unalias(t)

			ptr, ok := t.(*gotypes.Pointer)
			if ok {
				t = gotypes.Unalias(ptr.Elem())
			}

			named, isNamed := t.(*gotypes.Named)
			if isNamed {
				if seen[named.Origin()] {
					continue
				}

				seen[named.Origin()] = true

				for m := range named.Origin().Methods() {
					if members[m.Pos()] != nil {
						return depth
					}
				}
			}

			switch u := t.Underlying().(type) {
			case *gotypes.Struct:
				for f := range u.Fields() {
					if members[f.Origin().Pos()] != nil {
						return depth
					}

					if f.Embedded() {
						next = append(next, f.Type())
					}
				}
			case *gotypes.Interface:
				for m := range u.Methods() {
					if members[m.Origin().Pos()] != nil {
						return depth
					}
				}
			}
		}

		level = next
	}

	return -1
}

// checkSelections refuses newName where a selector of a renamed member would
// find another declaration of it, or a selector of newName would find the member.
func checkSelections(
	ws *types.Workspace, renamed map[token.Pos]gotypes.Object, oldName, newName string, refuse refusal,
) error {
	for _, pkg := range ws.Packages {
		for _, info := range []*gotypes.Info{pkg.TypesInfo, pkg.ExternalTestTypesInfo} {
			if info == nil {
				continue
			}

			for sel, selection := range info.Selections {
				obj := selection.Obj()

				if renamed[declarationOf(obj)] != nil {
					found, index, _ := gotypes.LookupFieldOrMethod(selection.Recv(), true, obj.Pkg(), newName)
					if found != nil || index != nil {
						return refuse(sel.Sel.Pos(), "%s would mean something else here", newName)
					}

					continue
				}

				if sel.Sel.Name != newName {
					continue
				}

				found, index, _ := gotypes.LookupFieldOrMethod(selection.Recv(), true, obj.Pkg(), oldName)
				if found != nil && renamed[declarationOf(found)] != nil && len(index) <= len(selection.Index()) {
					return refuse(sel.Sel.Pos(), "%s here would refer to the renamed %s", newName, oldName)
				}
			}
		}
	}

	return nil
}

func declaredByInterface(obj gotypes.Object) bool {
	f, ok := obj.(*gotypes.Func)
	return ok && f.Signature().Recv() != nil && gotypes.IsInterface(f.Signature().Recv().Type())
}

// checkImplementers refuses the rename of the methods in renamed when a value
// passes to an interface and only one of the two methods of that name, the
// interface's and the value's, changes: a type from outside the workspace keeps
// its method.
func checkImplementers(ws *types.Workspace, renamed map[token.Pos]gotypes.Object, method, newName string) error {
	// A type of the workspace that satisfies no interface with a renamed method
	// has nothing to answer for.
	declared := slices.Collect(maps.Values(renamed))
	if !slices.ContainsFunc(declared, declaredByInterface) {
		return nil
	}

	// keeps reports whether t has a method of that name that the rename leaves.
	keeps := func(t gotypes.Type) bool {
		obj, _, _ := gotypes.LookupFieldOrMethod(t, true, declared[0].Pkg(), method)
		impl, ok := obj.(*gotypes.Func)

		return ok && renamed[declarationOf(impl)] == nil
	}

	for _, flow := range analysis.InterfaceFlows(ws, method, keeps) {
		iface, ok := flow.Dst.Underlying().(*gotypes.Interface)
		if !ok {
			continue
		}

		for m := range iface.Methods() {
			if m.Name() != method {
				continue
			}

			obj, _, _ := gotypes.LookupFieldOrMethod(flow.Src, true, m.Pkg(), method)

			impl, ok := obj.(*gotypes.Func)
			if !ok {
				continue
			}

			asked, given := renamed[declarationOf(m)] != nil, renamed[declarationOf(impl)] != nil
			if asked == given {
				continue
			}

			byName := func(p *gotypes.Package) string { return p.Name() }
			why := fmt.Sprintf("its %s cannot be renamed with it", method)

			if given {
				why = fmt.Sprintf("the %s of that interface does not change with it", method)
			}

			use := "is used as"
			if flow.Asserted {
				use = "goes into an interface and may be asserted to"
			}

			return &types.RefactorError{
				Type: types.InvalidOperation,
				Message: fmt.Sprintf("cannot rename method %s to %s: at %s a value of type %s %s %s, and %s",
					method, newName, relPos(ws, flow.At), gotypes.TypeString(flow.Src, nil), use,
					gotypes.TypeString(flow.Dst, byName), why),
			}
		}
	}

	return nil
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
