package navigation

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/ast/astutil"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// Hover is what there is to say about an identifier or import path.
type Hover struct {
	Declaration
	At       Location // of what was asked about
	Link     string   // documentation on pkg.go.dev, for what is outside the workspace
	LinkName string
}

// longSignature is where what a generic function is declared as goes on a line of its own.
const longSignature = 60

// Hover describes what is at offset of the file at path. It is ErrNoIdentifier
// when nothing is named there.
func (s *Snapshot) Hover(ctx context.Context, file string, offset int) (*Hover, error) {
	n := s.n

	src, done, err := n.source(ctx, file)
	if err != nil {
		return nil, err
	}
	defer done()

	if src.clauseAt(offset) {
		return n.packageHover(src, src.pkg, src.file.Name.Name, src.span(src.file.Name), n.packageSources(src)), nil
	}

	spec := src.importAt(offset)
	if spec != nil {
		return n.importHover(src, strings.Trim(spec.Path.Value, "`\""), src.span(spec.Path))
	}

	id, err := src.identAt(offset)
	if err != nil {
		return nil, err
	}

	// An embedded field is declared here; what it is says more than its type.
	obj := src.info.Defs[id]
	if obj == nil {
		obj = src.info.Uses[id]
	}

	at := src.span(id)

	if obj == nil {
		// The x of "switch x := y.(type)" has the type of y.
		_, err = src.typeSwitchVar(id)
		if err != nil {
			return nil, err
		}

		t := src.typeAt(offset)
		if t == nil {
			return nil, ErrNoIdentifier
		}

		h := &Hover{At: at}
		h.Code = "var " + id.Name + " " + gotypes.TypeString(t, src.qualifier())

		return h, nil
	}

	imported, ok := obj.(*gotypes.PkgName)
	if ok {
		return n.importHover(src, imported.Imported().Path(), at)
	}

	if isBuiltin(obj) {
		return n.builtinHover(src, obj, at)
	}

	q := src.qualifier()
	h := &Hover{Declaration: Describe(src.view, obj, q), At: at}

	// A generic function is shown as instantiated here, with what it is declared as.
	instance, generic := src.info.Instances[id]

	fn, ok := obj.(*gotypes.Func)
	if ok && generic {
		sig, ok := instance.Type.(*gotypes.Signature)
		if ok {
			code := "func " + qualified(fn, q) + signatureCode(sig, q)

			space := " "
			if len(code) > longSignature {
				space = "\n"
			}

			h.Code = code + space + "// " + gotypes.TypeString(fn.Type(), q)
		}
	}

	name := linkAnchor(obj, h.Owner)
	if name != "" && !n.declares(obj.Pkg().Path()) {
		h.LinkName = obj.Pkg().Path() + "." + name
		h.Link = "https://pkg.go.dev/" + obj.Pkg().Path() + "#" + name
	}

	return h, nil
}

// qualifier names packages as the file imports them.
func (s *source) qualifier() gotypes.Qualifier {
	names := make(map[string]string)

	for _, spec := range s.file.Imports {
		if spec.Name != nil && spec.Name.Name != "_" && spec.Name.Name != "." {
			names[strings.Trim(spec.Path.Value, "`\"")] = spec.Name.Name
		}
	}

	return func(p *gotypes.Package) string {
		// An external test package shares its path with the package under test.
		if p.Path() == s.pkg && p.Name() == s.file.Name.Name {
			return ""
		}

		name, ok := names[p.Path()]
		if ok {
			return name
		}

		return p.Name()
	}
}

// linkAnchor returns what pkg.go.dev calls obj on its package's page, or ""
// when the page does not show it.
func linkAnchor(obj gotypes.Object, owner string) string {
	if !obj.Exported() {
		return ""
	}

	fn, ok := obj.(*gotypes.Func)
	if ok && fn.Signature().Recv() != nil {
		t := fn.Signature().Recv().Type()

		ptr, ok := t.(*gotypes.Pointer)
		if ok {
			t = ptr.Elem()
		}

		named, ok := t.(*gotypes.Named)
		if !ok || !named.Obj().Exported() {
			return ""
		}

		return named.Obj().Name() + "." + obj.Name()
	}

	v, ok := obj.(*gotypes.Var)
	if ok && v.IsField() {
		if !ast.IsExported(owner) {
			return ""
		}

		return owner + "." + obj.Name()
	}

	if obj.Parent() != obj.Pkg().Scope() {
		return ""
	}

	return obj.Name()
}

func (n *Navigator) builtinHover(src *source, obj gotypes.Object, at Location) (*Hover, error) {
	declared, err := n.builtin(obj)
	if err != nil {
		return nil, err
	}

	content, err := n.open.ReadFile(declared.Path)
	if err != nil {
		return nil, err
	}

	fset := token.NewFileSet()
	f := fset.AddFile(declared.Path, -1, len(content))
	f.SetLinesForContent(content)

	d, ok := DeclarationAt(src.view, fset.Position(f.Pos(declared.Offset)), obj.Name())
	if !ok {
		return nil, ErrNoIdentifier
	}

	switch obj := obj.(type) {
	case *gotypes.Const:
		d.Code = "const " + obj.Name() + " = " + d.Code
	case *gotypes.Nil:
		d.Code = "var nil Type"
	case *gotypes.Func:
		if obj.Signature().Recv() != nil {
			d.Code = funcCode(obj, src.qualifier())
		}
	}

	pkg := "builtin"
	if obj.Pkg() == gotypes.Unsafe {
		pkg = "unsafe"
	}

	return &Hover{Declaration: d, At: at, LinkName: pkg + "." + obj.Name(), Link: "https://pkg.go.dev/" + pkg + "#" + obj.Name()}, nil
}

func (n *Navigator) importHover(src *source, importPath string, at Location) (*Hover, error) {
	files, err := n.filesOf(src, importPath)
	if err != nil {
		return nil, err
	}

	return n.packageHover(src, importPath, path.Base(importPath), at, files), nil
}

// packageHover describes the package of files, under name unless they say otherwise.
func (n *Navigator) packageHover(src *source, importPath, name string, at Location, files []string) *Hover {
	h := &Hover{At: at}

	for _, file := range files {
		f := n.parseClause(token.NewFileSet(), file)
		if f == nil {
			continue
		}

		name = f.Name.Name

		if f.Doc != nil {
			h.Doc = f.Doc.Text()
			break
		}
	}

	h.Code = "package " + name

	if !n.declares(importPath) {
		h.LinkName, h.Link = importPath, "https://pkg.go.dev/"+importPath
	}

	return h
}

// parseClause returns the file at path up to its package clause, or nil.
func (n *Navigator) parseClause(fset *token.FileSet, path string) *ast.File {
	content, err := n.open.ReadFile(path)
	if err != nil {
		return nil
	}

	f, err := parser.ParseFile(fset, path, content, parser.PackageClauseOnly|parser.ParseComments)
	if err != nil {
		return nil
	}

	return f
}

// clauseAt reports whether offset is in the name of the package clause.
func (s *source) clauseAt(offset int) bool {
	pos := s.fset.File(s.file.FileStart).Pos(offset)

	return s.file.Name.Pos() <= pos && pos <= s.file.Name.End()
}

// packageSources returns the files of the package src belongs to, under every
// build configuration, by name.
func (n *Navigator) packageSources(src *source) []string {
	if src.dep != nil {
		return src.dep.Files()
	}

	var out []string

	file := src.path()
	m := n.moduleOf(file)

	for _, f := range m.set.Sources().Dir(filepath.Dir(file)) {
		if f.AST != nil && f.AST.Name != nil && f.AST.Name.Name == src.file.Name.Name {
			out = append(out, f.Path)
		}
	}

	return out
}

func (s *source) path() string { return s.fset.File(s.file.FileStart).Name() }

// packageDefinition returns the clause that documents the package, or else the
// one of the file asked from.
func (n *Navigator) packageDefinition(src *source) Location {
	for _, file := range n.packageSources(src) {
		fset := token.NewFileSet()

		f := n.parseClause(fset, file)
		if f != nil && f.Doc != nil {
			return clauseSpan(fset, f)
		}
	}

	return src.span(src.file.Name)
}

func clauseSpan(fset *token.FileSet, f *ast.File) Location {
	tf := fset.File(f.Name.Pos())
	return Location{Path: tf.Name(), Offset: tf.Offset(f.Name.Pos()), End: tf.Offset(f.Name.End())}
}

// packageReferences returns the clauses of src's package and the imports of it
// in the workspace.
func (n *Navigator) packageReferences(ctx context.Context, src *source) (*References, error) {
	refs := &References{}

	for _, file := range n.packageSources(src) {
		fset := token.NewFileSet()

		f := n.parseClause(fset, file)
		if f != nil {
			refs.Declarations = append(refs.Declarations, clauseSpan(fset, f))
		}
	}

	// An external test package has no importers.
	if strings.HasSuffix(src.file.Name.Name, "_test") && strings.HasSuffix(src.path(), "_test.go") {
		return refs, nil
	}

	for _, m := range n.modules {
		err := ctx.Err()
		if err != nil {
			return nil, err
		}

		refs.Uses = append(refs.Uses, importsOf(m.set, src.pkg)...)
	}

	sortLocations(refs.Uses)

	return refs, nil
}

// importsOf returns the import specs of set's files that name pkg.
func importsOf(set *analysis.WorkspaceSet, pkg string) []Location {
	var out []Location

	tree := set.Sources()
	fset := set.Primary().Workspace.FileSet

	for _, dir := range tree.Dirs() {
		for _, f := range tree.Dir(dir) {
			if f.AST == nil {
				continue
			}

			for _, spec := range f.AST.Imports {
				if strings.Trim(spec.Path.Value, "`\"") == pkg {
					tf := fset.File(spec.Pos())
					out = append(out, Location{Path: f.Path, Offset: tf.Offset(spec.Pos()), End: tf.Offset(spec.End())})
				}
			}
		}
	}

	return out
}

// TypeDefinition returns where the named types in the type of the innermost
// expression at offset are declared: those of the elements of a pointer, slice,
// array or channel, and of a function's results.
func (s *Snapshot) TypeDefinition(ctx context.Context, path string, offset int) ([]Location, error) {
	n := s.n

	src, done, err := n.source(ctx, path)
	if err != nil {
		return nil, err
	}
	defer done()

	var out []Location

	for _, name := range typeNames(src.typeAt(offset)) {
		var at Location

		if isBuiltin(name) {
			at, err = n.builtin(name)
		} else {
			at, err = src.locate(name)
		}

		if errors.Is(err, ErrNoIdentifier) {
			continue
		}

		if err != nil {
			return nil, err
		}

		out = append(out, at)
	}

	return out, nil
}

// The two functions below are adapted from gopls, whose BSD license is at
// https://go.dev/LICENSE: Copyright 2023 The Go Authors.

// typeAt returns the type of the innermost expression at offset that has one, or nil.
func (s *source) typeAt(offset int) gotypes.Type {
	pos := s.fset.File(s.file.FileStart).Pos(offset)

	id, err := s.identAt(offset)
	if err == nil {
		pos = id.Pos()
	}

	nodes, _ := astutil.PathEnclosingInterval(s.file, pos, pos)

	for i, node := range nodes {
		expr, ok := node.(ast.Expr)
		if !ok {
			continue
		}

		// The x of "switch x := y.(type)" has no type of its own.
		if i+2 < len(nodes) {
			assign, ok := nodes[i+1].(*ast.AssignStmt)
			_, inSwitch := nodes[i+2].(*ast.TypeSwitchStmt)

			if ok && inSwitch && assign.Lhs[0] == expr {
				assert, ok := assign.Rhs[0].(*ast.TypeAssertExpr)
				if ok {
					expr = assert.X
				}
			}
		}

		id, ok := expr.(*ast.Ident)
		if !ok {
			t := s.info.TypeOf(expr)
			if t != nil {
				return t
			}

			continue
		}

		obj := s.info.ObjectOf(id)
		if obj != nil && obj.Type() != nil {
			return obj.Type()
		}
	}

	return nil
}

func typeNames(t gotypes.Type) []*gotypes.TypeName {
	switch t := t.(type) {
	case *gotypes.Alias:
		return []*gotypes.TypeName{t.Origin().Obj()}
	case *gotypes.Named:
		return []*gotypes.TypeName{t.Origin().Obj()}
	case *gotypes.Pointer:
		return typeNames(t.Elem())
	case *gotypes.Array:
		return typeNames(t.Elem())
	case *gotypes.Slice:
		return typeNames(t.Elem())
	case *gotypes.Chan:
		return typeNames(t.Elem())
	case *gotypes.Signature:
		return typeNames(t.Results())
	case *gotypes.Tuple:
		var out []*gotypes.TypeName

		for v := range t.Variables() {
			out = append(out, typeNames(v.Type())...)
		}

		return out
	case *gotypes.Basic:
		name, ok := gotypes.Universe.Lookup(t.Name()).(*gotypes.TypeName)
		if ok {
			return []*gotypes.TypeName{name}
		}
	}

	return nil
}
