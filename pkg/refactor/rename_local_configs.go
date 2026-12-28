package refactor

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// ErrNotLocal reports that there is no local name at a position: what is there
// is a package-level name, a field, a method, a builtin or no name at all.
var ErrNotLocal = errors.New("not a local name")

// errNotInBuild reports a file that a view does not include.
var errNotInBuild = errors.New("not a Go file that a build of the workspace includes")

// renameLocalPlanner plans RenameLocalAcrossConfigs in one view.
type renameLocalPlanner struct {
	typesRun
	req types.RenameLocalRequest
}

func (p *renameLocalPlanner) planIn(v *analysis.View, _ types.SymbolKeySet) (configResult, error) {
	f, err := openLocalFile(v, p.req.File)
	if errors.Is(err, errNotInBuild) {
		return configResult{absent: fmt.Errorf("%s is %w", p.req.File, err)}, nil
	}

	if err != nil {
		return configResult{}, err
	}

	pos, err := f.pos(p.req.Offset)
	if err != nil {
		return configResult{}, err
	}

	target, err := f.nameAt(pos)
	if err != nil {
		return configResult{}, err
	}

	err = f.check(target, p.req.NewName)
	if err != nil {
		return configResult{}, err
	}

	return configResult{plan: f.plan(target, p.req.NewName)}, nil
}

// localFile is one type-checked file of a view.
type localFile struct {
	ws      *types.Workspace
	path    string
	content []byte
	ast     *ast.File
	tok     *token.File
	info    *gotypes.Info
	names   []localIdent
}

// localIdent is an identifier with the innermost scope around it.
type localIdent struct {
	id       *ast.Ident
	scope    *gotypes.Scope
	selected bool // the Sel of a selector, which no scope resolves
}

// localName is a local declaration to rename.
type localName struct {
	name string
	// objs holds one object, or one per clause for the variable of a type switch.
	objs []gotypes.Object
	// guard is the identifier that declares a type switch variable, which has
	// no object of its own.
	guard *ast.Ident
	// spec is the import that declares the name without writing it.
	spec *ast.ImportSpec
}

// openLocalFile type-checks the package of path in v. It returns errNotInBuild
// when v does not include the file.
func openLocalFile(v *analysis.View, path string) (*localFile, error) {
	// A file with a syntax error may be no part of the package at all.
	src := v.Sources().File(path)
	if src != nil && src.Err != nil && v.Config.MatchesFile(src) {
		return nil, &types.RefactorError{
			Type:    types.ParseError,
			Message: fmt.Sprintf("%s has a syntax error: %v", relToRoot(v.Workspace, path), src.Err),
			File:    path,
		}
	}

	pkg, file := checkedFile(v, path)
	if file == nil {
		return nil, errNotInBuild
	}

	// A test file with a type error is left out of the check.
	if pkg.TypesInfo == nil || pkg.TypesInfo.Scopes[file.AST] == nil {
		v = v.Lenient()
		pkg, file = checkedFile(v, path)
	}

	f := &localFile{ws: v.Workspace, path: file.Path, content: file.OriginalContent, ast: file.AST}

	if pkg.TypesInfo == nil || pkg.TypesInfo.Scopes[file.AST] == nil {
		return nil, f.refuse(types.InvalidOperation, "%s does not type-check: %v", relToRoot(v.Workspace, path), pkg.ExcludedTestFiles[filepath.Base(path)])
	}

	f.info = pkg.TypesInfo
	f.tok = v.Workspace.FileSet.File(file.AST.FileStart)
	f.collectIdents()

	return f, nil
}

// checkedFile returns the file at path and its package, type-checked, or nils
// when v does not include it.
func checkedFile(v *analysis.View, path string) (*types.Package, *types.File) {
	pkg := v.Workspace.Packages[filepath.Dir(path)]
	if pkg == nil {
		return nil, nil
	}

	file := pkg.Files[filepath.Base(path)]
	if file == nil {
		file = pkg.TestFiles[filepath.Base(path)]
	}

	if file != nil {
		v.Parser.EnsureTypeChecked(v.Workspace, pkg)
	}

	return pkg, file
}

func (f *localFile) collectIdents() {
	selected := make(map[*ast.Ident]bool)

	ast.PreorderStack(f.ast, nil, func(n ast.Node, stack []ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			selected[n.Sel] = true
		case *ast.Ident:
			f.names = append(f.names, localIdent{id: n, scope: f.scopeOf(stack), selected: selected[n]})
		}

		return true
	})
}

// scopeOf returns the innermost scope of the nodes of stack. go/types.Scope.Innermost
// does not do: the scope of a function leaves out its signature.
func (f *localFile) scopeOf(stack []ast.Node) *gotypes.Scope {
	for _, n := range slices.Backward(stack) {
		switch fn := n.(type) {
		case *ast.FuncDecl:
			n = fn.Type
		case *ast.FuncLit:
			n = fn.Type
		}

		scope := f.info.Scopes[n]
		if scope != nil {
			return scope
		}
	}

	return nil
}

func (f *localFile) refuse(kind types.ErrorType, format string, args ...any) error {
	return &types.RefactorError{Type: kind, Message: fmt.Sprintf(format, args...), File: f.path}
}

func (f *localFile) pos(offset int) (token.Pos, error) {
	if offset < 0 || offset > f.tok.Size() {
		return token.NoPos, f.refuse(types.InvalidOperation, "offset %d is outside %s", offset, relToRoot(f.ws, f.path))
	}

	return f.tok.Pos(offset), nil
}

// place formats pos as root-relative file:line.
func (f *localFile) place(pos token.Pos) string { return relPos(f.ws, pos) }

// identAt returns the identifier that holds pos, or else the one that ends there.
func (f *localFile) identAt(pos token.Pos) *ast.Ident {
	var ending *ast.Ident

	for _, n := range f.names {
		if n.id.Pos() <= pos && pos < n.id.End() {
			return n.id
		}

		if pos == n.id.End() {
			ending = n.id
		}
	}

	return ending
}

// nameAt returns the local name written at pos.
func (f *localFile) nameAt(pos token.Pos) (*localName, error) {
	notLocal := fmt.Errorf("%s: %w", f.place(pos), ErrNotLocal)

	for _, spec := range f.ast.Imports {
		if spec.Name != nil || pos < spec.Path.Pos() || pos >= spec.Path.End() {
			continue
		}

		obj := f.info.Implicits[spec]
		if obj == nil {
			return nil, notLocal
		}

		return &localName{name: obj.Name(), objs: []gotypes.Object{obj}, spec: spec}, nil
	}

	id := f.identAt(pos)
	if id == nil || id == f.ast.Name {
		return nil, notLocal
	}

	if id.Name == "_" {
		return nil, f.refuse(types.InvalidOperation, "%s: _ cannot be renamed", f.place(pos))
	}

	obj := f.info.Uses[id] // before Defs, which holds the field of an embedded type
	if obj == nil {
		obj = f.info.Defs[id]
	}

	declared := id.Pos()
	if obj != nil {
		declared = obj.Pos()
	}

	target := &localName{name: id.Name}

	target.guard, target.objs = f.typeSwitchAt(declared)
	if len(target.objs) > 0 {
		return target, nil
	}

	if obj == nil {
		_, defined := f.info.Defs[id]
		if defined {
			return nil, notLocal
		}

		return nil, f.refuse(types.InvalidOperation, "%s at %s does not resolve", id.Name, f.place(id.Pos()))
	}

	if !isLocal(obj) {
		return nil, notLocal
	}

	target.objs = []gotypes.Object{obj}

	// The name of an import may be left to the package.
	pkgName, ok := obj.(*gotypes.PkgName)
	if ok {
		for _, spec := range f.ast.Imports {
			if f.info.Implicits[spec] == pkgName {
				target.spec = spec
			}
		}
	}

	return target, nil
}

// typeSwitchAt returns the variable of the type switch that declares it at pos,
// and its object in each clause.
func (f *localFile) typeSwitchAt(pos token.Pos) (guard *ast.Ident, objs []gotypes.Object) {
	ast.Inspect(f.ast, func(n ast.Node) bool {
		sw, ok := n.(*ast.TypeSwitchStmt)
		if !ok {
			return true
		}

		assign, ok := sw.Assign.(*ast.AssignStmt)
		if !ok || assign.Lhs[0].Pos() != pos {
			return true
		}

		guard, _ = assign.Lhs[0].(*ast.Ident)

		for _, clause := range sw.Body.List {
			obj := f.info.Implicits[clause]
			if obj != nil {
				objs = append(objs, obj)
			}
		}

		return false
	})

	return guard, objs
}

// isLocal reports whether obj is declared inside one file.
func isLocal(obj gotypes.Object) bool {
	switch obj.(type) {
	case *gotypes.Label, *gotypes.PkgName:
		return true
	}

	// A field or method has no scope; a dot import's has that of its package.
	return obj.Pkg() != nil && obj.Parent() != nil && obj.Parent() != obj.Pkg().Scope()
}

// check refuses newName when it cannot replace the name of target.
func (f *localFile) check(target *localName, newName string) error {
	cannot := "cannot rename " + target.name + " to " + newName

	err := CheckNewName(newName)
	if err != nil {
		return err
	}

	if newName == target.name {
		return f.refuse(types.InvalidOperation, "%s is already the name", newName)
	}

	_, isLabel := target.objs[0].(*gotypes.Label)
	if isLabel {
		return f.checkLabel(target.objs[0], newName, cannot)
	}

	for _, obj := range target.objs {
		err = f.checkObject(obj, newName, cannot)
		if err != nil {
			return err
		}
	}

	return nil
}

// checkLabel refuses newName when the function of label has a label of that
// name. Labels are apart from other names, and a closure has its own.
func (f *localFile) checkLabel(label gotypes.Object, newName, cannot string) error {
	var body *ast.BlockStmt

	ast.Inspect(f.ast, func(n ast.Node) bool {
		if n == nil || label.Pos() < n.Pos() || label.Pos() >= n.End() {
			return false
		}

		switch fn := n.(type) {
		case *ast.FuncDecl:
			body = fn.Body
		case *ast.FuncLit:
			body = fn.Body
		}

		return true
	})

	var err error

	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.LabeledStmt:
			if n.Label.Name == newName {
				err = f.refuse(types.NameConflict, "%s: label %s is already declared in that scope (%s)", cannot, newName, f.place(n.Pos()))
			}
		}

		return err == nil
	})

	return err
}

// checkObject refuses newName when it is declared beside obj, when a use of obj
// would resolve to another declaration of it, or when a use of it would resolve
// to obj.
func (f *localFile) checkObject(obj gotypes.Object, newName, cannot string) error {
	scope := obj.Parent()
	other := scope.Lookup(newName)

	_, isImport := obj.(*gotypes.PkgName)
	if isImport {
		if newName == "init" {
			return f.refuse(types.InvalidOperation, "%s: init cannot name an import", cannot)
		}
		// No name may be declared by both a file and its package.
		if other == nil {
			other = scope.Parent().Lookup(newName)
		}
	}

	if other != nil {
		return f.refuse(types.NameConflict, "%s: %s is already declared in that scope (%s)", cannot, newName, f.place(other.Pos()))
	}

	_, isType := obj.(*gotypes.TypeName)

	for _, n := range f.names {
		used := f.info.Uses[n.id]

		field, ok := f.info.Defs[n.id].(*gotypes.Var)
		if isType && used == obj && ok && field.Embedded() {
			return f.refuse(types.InvalidOperation, "%s: %s is embedded at %s, so it names a field too", cannot, obj.Name(), f.place(n.id.Pos()))
		}

		if used == obj {
			shadow := hiding(n.scope, n.id.Pos(), newName, scope)
			if shadow != nil {
				return f.refuse(types.NameConflict, "%s: at %s the name %s refers to a local declaration (%s)",
					cannot, f.place(n.id.Pos()), newName, f.place(shadow.Pos()))
			}
		}

		if n.selected || !encloses(scope, n.scope) {
			continue
		}

		if n.id.Name == obj.Name() && f.unresolved(n.id) {
			return f.refuse(types.InvalidOperation, "%s: %s at %s does not resolve, so it may be a use", cannot, obj.Name(), f.place(n.id.Pos()))
		}

		if n.id.Name != newName || used == nil {
			continue
		}

		declaredIn, found := n.scope.LookupParent(newName, n.id.Pos())
		_, visible := scope.LookupParent(obj.Name(), n.id.Pos())

		if found == used && declaredIn != scope && encloses(declaredIn, scope) && visible == obj {
			return f.refuse(types.NameConflict, "%s: %s at %s would refer to the renamed %s", cannot, newName, f.place(n.id.Pos()), obj.Name())
		}
	}

	return nil
}

// unresolved reports whether the type check left id without a meaning.
func (f *localFile) unresolved(id *ast.Ident) bool {
	_, defined := f.info.Defs[id]
	return !defined && f.info.Uses[id] == nil && id != f.ast.Name
}

// plan rewrites every place that writes the name of target.
func (f *localFile) plan(target *localName, newName string) *types.RefactoringPlan {
	plan := &types.RefactoringPlan{AffectedFiles: []string{f.path}, Reversible: true}
	description := "Rename " + target.name + " to " + newName

	if target.spec != nil {
		at := f.tok.Offset(target.spec.Path.Pos())
		plan.Changes = append(plan.Changes, types.Change{File: f.path, Start: at, End: at, NewText: importName(f.content, at, newName), Description: description})
	}

	for _, n := range f.names {
		if n.id != target.guard && !slices.Contains(target.objs, f.info.Uses[n.id]) &&
			(f.info.Uses[n.id] != nil || !slices.Contains(target.objs, f.info.Defs[n.id])) {
			continue
		}

		at := f.tok.Offset(n.id.Pos())
		plan.Changes = append(plan.Changes, types.Change{
			File: f.path, Start: at, End: at + len(target.name),
			OldText: target.name, NewText: newName, Description: description,
		})
	}

	return plan
}

// LocalAt returns the offset in file of the local called name on line, the one
// written at column when that is not 0. Columns count bytes from 1.
func (e *DefaultEngine) LocalAt(file string, line, column int, name string) (int, error) {
	// by the column each local is first written at
	found := make(map[int]int)

	var included bool
	var refused error

	_, _, err := e.EachView(func(v *analysis.View) ([]string, error) {
		f, err := openLocalFile(v, file)
		if errors.Is(err, errNotInBuild) {
			return nil, nil
		}

		if err != nil {
			return nil, err
		}

		included = true

		if line < 1 || line > f.tok.LineCount() {
			return nil, f.refuse(types.InvalidOperation, "%s has no line %d", relToRoot(f.ws, f.path), line)
		}

		seen := make(map[token.Pos]bool)

		for _, pos := range f.writtenOn(line, name) {
			target, err := f.nameAt(pos)
			if err != nil {
				if !errors.Is(err, ErrNotLocal) {
					refused = err
				}

				continue
			}

			at := f.tok.Position(pos)
			if seen[target.objs[0].Pos()] || column != 0 && (column < at.Column || column >= at.Column+len(name)) {
				continue
			}

			seen[target.objs[0].Pos()] = true
			found[at.Column] = at.Offset
		}

		return nil, nil
	})

	columns := slices.Sorted(maps.Keys(found))

	switch {
	case err != nil:
		return 0, err
	case len(columns) == 1:
		return found[columns[0]], nil
	case len(columns) > 1:
		listed := make([]string, len(columns))
		for i, c := range columns {
			listed[i] = strconv.Itoa(c)
		}

		return 0, fmt.Errorf("%d locals named %s on %s:%d, at columns %s; give column to pick one", len(columns), name, file, line, strings.Join(listed, ", "))
	case refused != nil:
		return 0, refused
	case !included:
		return 0, fmt.Errorf("%s is %w", file, errNotInBuild)
	}

	return 0, fmt.Errorf("no local named %s on %s:%d: %w; leave out file and line to rename a package-level name", name, file, line, ErrNotLocal)
}

// importName is what inserts name before the import path at offset at of content.
func importName(content []byte, at int, name string) string {
	// Only the keyword can stand against the path.
	if at > 0 && content[at-1] == 't' {
		return " " + name + " "
	}

	return name + " "
}

// writtenOn returns where line writes name, or imports a package under it.
func (f *localFile) writtenOn(line int, name string) []token.Pos {
	var at []token.Pos

	for _, n := range f.names {
		if n.id.Name == name && f.tok.Line(n.id.Pos()) == line {
			at = append(at, n.id.Pos())
		}
	}

	for _, spec := range f.ast.Imports {
		obj := f.info.Implicits[spec]
		if obj != nil && obj.Name() == name && f.tok.Line(spec.Path.Pos()) == line {
			at = append(at, spec.Path.Pos())
		}
	}

	return at
}
