package refactor

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/go/ast/inspector"

	"github.com/mamaar/gorefactor/pkg/types"
)

const unimplemented = `panic("unimplemented")`

// StubMethods declares the methods that the value at offset of the file at path
// lacks to be of the interface it is used as.
func (e *DefaultEngine) StubMethods(ws *types.Workspace, path string, offset int) (*types.RefactoringPlan, error) {
	g := e.generator(ws)

	ev, found, err := g.at(path, offset)
	if err != nil {
		return nil, err
	}

	// The innermost expression that begins here and is used as an interface it
	// does not implement.
	for _, c := range slices.Backward(found) {
		expr, ok := c.Node().(ast.Expr)
		// A type written at the value, as that of a literal, is no value.
		if !ok || g.offset(expr.Pos()) != offset || ev.info.Types[expr].IsType() {
			continue
		}

		want := expectedType(ev.info, c)
		have := ev.info.TypeOf(expr)

		if want == nil || have == nil || !gotypes.IsInterface(want) || gotypes.Implements(have, want.Underlying().(*gotypes.Interface)) {
			continue
		}

		_, pointer := gotypes.Unalias(have).(*gotypes.Pointer)

		named := namedOf(have)
		if named == nil {
			return nil, refuseGenerating("only a named type can be given methods")
		}

		return g.implement(named, &pointer, want)
	}

	return nil, refuseGenerating("no value here is used as an interface it does not implement")
}

// expectedType returns the type that the expression at c is used as, or nil.
func expectedType(info *gotypes.Info, c inspector.Cursor) gotypes.Type {
	for {
		if kind, _ := c.ParentEdge(); kind != edge.ParenExpr_X {
			break
		}

		c = c.Parent()
	}

	kind, i := c.ParentEdge()

	switch p := c.Parent().Node().(type) {
	case *ast.CallExpr:
		fun := info.Types[p.Fun]
		if kind == edge.CallExpr_Args && fun.IsType() {
			return fun.Type
		}

		// destinationType leaves out what a generic function takes.
		if kind == edge.CallExpr_Args {
			return paramTypeOf(info, c)
		}
	case *ast.SendStmt:
		ch, ok := info.TypeOf(p.Chan).Underlying().(*gotypes.Chan)
		if ok && kind == edge.SendStmt_Value {
			return ch.Elem()
		}

		return nil
	case *ast.ReturnStmt:
		sig := signatureAround(info, c)
		if sig == nil || sig.Results().Len() != len(p.Results) {
			return nil
		}

		return sig.Results().At(i).Type()
	case *ast.AssignStmt:
		if kind == edge.AssignStmt_Rhs && p.Tok == token.ASSIGN && len(p.Lhs) == len(p.Rhs) && !isBlank(p.Lhs[i]) {
			return info.TypeOf(p.Lhs[i])
		}

		return nil
	}

	return destinationType(info, c)
}

func signatureAround(info *gotypes.Info, c inspector.Cursor) *gotypes.Signature {
	var t gotypes.Type

	switch f := enclosingFunc(c).(type) {
	case *ast.FuncDecl:
		obj := info.Defs[f.Name]
		if obj != nil {
			t = obj.Type()
		}
	case *ast.FuncLit:
		t = info.TypeOf(f)
	}

	sig, _ := t.(*gotypes.Signature)

	return sig
}

// namedOf returns the named type of t or of what t points to, or nil.
func namedOf(t gotypes.Type) *gotypes.Named {
	t = gotypes.Unalias(t)

	ptr, ok := t.(*gotypes.Pointer)
	if ok {
		t = gotypes.Unalias(ptr.Elem())
	}

	named, _ := t.(*gotypes.Named)

	return named
}

// receiverDecls is where the methods of a type are declared.
type receiverDecls struct {
	pkg  *types.Package
	file *types.File // that declares the type
	spec *ast.TypeSpec
	// after is where a method is written.
	after   int
	methods []*ast.FuncDecl
}

func (g *generator) receiverDecls(obj *gotypes.TypeName) (*receiverDecls, error) {
	pkg, file, err := g.declaredIn(obj)
	if err != nil {
		return nil, err
	}

	d := &receiverDecls{pkg: pkg, file: file}

	var end token.Pos

	for _, decl := range file.AST.Decls {
		switch decl := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				s, ok := spec.(*ast.TypeSpec)
				if ok && g.ws.FileSet.Position(s.Name.Pos()) == g.ws.FileSet.Position(obj.Pos()) {
					d.spec = s
					end = max(end, decl.End())
				}
			}
		case *ast.FuncDecl:
			if receiverTypeName(decl) == obj.Name() {
				end = max(end, decl.End())
			}
		}
	}

	if d.spec == nil {
		return nil, refuseGenerating("%s is not declared at package level", obj.Name())
	}

	// Past a comment that ends the line.
	d.after = g.offset(end)
	if i := bytes.IndexByte(file.OriginalContent[d.after:], '\n'); i >= 0 {
		d.after += i
	} else {
		d.after = len(file.OriginalContent)
	}

	for _, files := range []map[string]*types.File{pkg.Files, pkg.TestFiles} {
		for _, name := range slices.Sorted(maps.Keys(files)) {
			for _, decl := range files[name].AST.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if ok && receiverTypeName(fn) == obj.Name() {
					d.methods = append(d.methods, fn)
				}
			}
		}
	}

	return d, nil
}

// receiver returns what a new method of obj calls its receiver, not one of
// taken, and whether it is a pointer: as the other methods have it, or for a
// type without them as pointer says.
func (d *receiverDecls) receiver(obj *gotypes.TypeName, pointer *bool, taken map[string]bool) (name string, isPointer bool) {
	_, structure := obj.Type().Underlying().(*gotypes.Struct)
	isPointer = structure

	for _, fn := range d.methods {
		_, star := fn.Recv.List[0].Type.(*ast.StarExpr)
		isPointer = star

		if names := fn.Recv.List[0].Names; len(names) > 0 && names[0].Name != "_" && name == "" {
			name = names[0].Name
		}

		if star {
			break
		}
	}

	if pointer != nil {
		// A value is given: only a method of the value makes it implement.
		isPointer = *pointer && (len(d.methods) == 0 || isPointer)
	}

	if name == "" {
		first, _ := utf8.DecodeRuneInString(obj.Name())
		name = string(unicode.ToLower(first))
	}

	return unused(name, taken), isPointer
}

// unused returns name, or name with the first number that is not in taken.
func unused(name string, taken map[string]bool) string {
	out := name
	for n := 1; taken[out]; n++ {
		out = name + strconv.Itoa(n)
	}

	return out
}

// receiverText writes obj as the receiver of a method, pointed to or not.
func receiverText(obj *gotypes.TypeName, pointer bool) string {
	text := obj.Name()

	named, ok := obj.Type().(*gotypes.Named)
	if ok && named.TypeParams().Len() > 0 {
		var params []string
		for p := range named.TypeParams().TypeParams() {
			params = append(params, p.Obj().Name())
		}

		text += "[" + strings.Join(params, ", ") + "]"
	}

	if pointer {
		return "*" + text
	}

	return text
}

// implement declares the methods of want that named lacks. pointer says that a
// pointer to named is what has to implement it, and is nil when either may.
func (g *generator) implement(named *gotypes.Named, pointer *bool, want gotypes.Type) (*types.RefactoringPlan, error) {
	obj := named.Origin().Obj()

	iface, ok := want.Underlying().(*gotypes.Interface)
	if !ok {
		return nil, refuseGenerating("%s is no interface", want)
	}

	if !iface.IsMethodSet() {
		return nil, refuseGenerating("%s constrains type parameters: no value is of it", gotypes.TypeString(want, nil))
	}

	if gotypes.IsInterface(named) {
		return nil, refuseGenerating("%s is an interface, which has no method bodies", obj.Name())
	}

	decls, err := g.receiverDecls(obj)
	if err != nil {
		return nil, err
	}

	imports := g.importsOf(decls.pkg, decls.file)
	own := packagePathToImportPath(g.ws, decls.pkg.Path)

	var missing []*gotypes.Func

	for m := range iface.Methods() {
		had, _, _ := gotypes.LookupFieldOrMethod(gotypes.NewPointer(named), true, m.Pkg(), m.Name())

		fn, isMethod := had.(*gotypes.Func)

		switch {
		case had == nil:
			if !m.Exported() && m.Pkg().Path() != own {
				return nil, refuseGenerating("only %s can declare its method %s", m.Pkg().Path(), m.Name())
			}

			err := refuseDeclaredInLeftOut(g.ws, decls.file, obj.Name(), m.Name())
			if err != nil {
				return nil, err
			}

			missing = append(missing, m)
		case !isMethod:
			return nil, refuseGenerating("%s has a field %s, so it cannot have the method", obj.Name(), m.Name())
		case !gotypes.Identical(fn.Type(), m.Type()):
			return nil, refuseGenerating("%s has a method %s with another signature", obj.Name(), m.Name())
		}
	}

	if len(missing) == 0 {
		return nil, refuseGenerating("%s has every method of %s", obj.Name(), gotypes.TypeString(want, nil))
	}

	// What the signatures are written with, which no receiver may hide.
	taken := map[string]bool{}
	signatures := make([]string, len(missing))

	for i, m := range missing {
		sig := m.Signature()

		err := nameable(sig, imports)
		if err != nil {
			return nil, err
		}

		for _, tuple := range []*gotypes.Tuple{sig.Params(), sig.Results()} {
			for v := range tuple.Variables() {
				taken[v.Name()] = true
			}
		}

		var text bytes.Buffer
		gotypes.WriteSignature(&text, sig, imports.qualifier)
		signatures[i] = text.String()
	}

	for _, name := range imports.names {
		taken[name] = true
	}

	name, isPointer := decls.receiver(obj, pointer, taken)

	var text strings.Builder

	for i, m := range missing {
		fmt.Fprintf(&text, "\n\nfunc (%s %s) %s%s {\n\t%s\n}", name, receiverText(obj, isPointer), m.Name(), signatures[i], unimplemented)
	}

	g.insert(decls.file, decls.after, text.String(), "Declare the missing methods of "+obj.Name())

	return g.planForType("declaring the methods of "+obj.Name(), decls.pkg)
}

// ImplementInterfaceRequest names a type of the workspace and an interface for
// it to implement.
type ImplementInterfaceRequest struct {
	Type    string
	Package string // of the type, needed when several declare it
	// Interface is written as the type's package would: "Shape", "io.Reader",
	// "Set[int]", or with the import path, "example.com/m/shapes.Shape".
	Interface string
	// InterfacePackage, when set, is the import path of the package that
	// declares Interface, which is then its bare name.
	InterfacePackage string
	// Pointer is the receiver of a type that has no methods yet.
	Pointer *bool
}

// ImplementInterface declares the methods of the interface that the type lacks.
func (e *DefaultEngine) ImplementInterface(ws *types.Workspace, req ImplementInterfaceRequest) (*types.RefactoringPlan, error) {
	g := e.generator(ws)
	g.parser.EnsureAllTypeChecked(ws)

	named, _, err := (&implementationsRun{pkg: req.Package, typeName: req.Type}).lookup(ws)
	if err != nil {
		return nil, err
	}

	if named == nil {
		return nil, refuseGenerating("type %s not found", req.Type)
	}

	pkg, file, err := g.declaredIn(named.Obj())
	if err != nil {
		return nil, err
	}

	want, err := g.interfaceNamed(pkg, file, named, req.InterfacePackage, req.Interface)
	if err != nil {
		return nil, err
	}

	if req.Pointer == nil {
		return g.implement(named, nil, want)
	}

	// The choice is for a type without methods; the others keep theirs.
	decls, err := g.receiverDecls(named.Obj())
	if err != nil {
		return nil, err
	}

	if len(decls.methods) > 0 {
		return g.implement(named, nil, want)
	}

	return g.implement(named, req.Pointer, want)
}

// interfaceNamed returns the interface that text names in file, or in the
// package at from when that is set, instantiated with its type arguments, or
// with the type parameters of t.
func (g *generator) interfaceNamed(pkg *types.Package, file *types.File, t *gotypes.Named, from, text string) (gotypes.Type, error) {
	name, arguments, generic := strings.Cut(text, "[")

	var (
		found *gotypes.TypeName
		err   error
	)

	if from == "" {
		found, err = g.typeNamed(pkg, file, name)
	} else {
		found, err = g.typeAt(from, name)
	}

	if err != nil {
		return nil, err
	}

	named, _ := gotypes.Unalias(found.Type()).(*gotypes.Named)
	if named == nil || named.TypeParams().Len() == 0 {
		if generic {
			return nil, refuseGenerating("%s takes no type arguments", name)
		}

		return found.Type(), nil
	}

	var args []gotypes.Type

	switch {
	case generic:
		expr, err := parser.ParseExpr("_[" + arguments)
		if err != nil {
			return nil, refuseGenerating("%s is no list of type arguments", "["+arguments)
		}

		var list []ast.Expr

		switch x := expr.(type) {
		case *ast.IndexExpr:
			list = []ast.Expr{x.Index}
		case *ast.IndexListExpr:
			list = x.Indices
		}

		for _, a := range list {
			value, err := gotypes.Eval(g.ws.FileSet, typesPkgOf(pkg, file), file.AST.Name.Pos(), gotypes.ExprString(a))
			if err != nil || !value.IsType() {
				return nil, refuseGenerating("%s is no type that %s can name", gotypes.ExprString(a), pkg.ImportPath)
			}

			args = append(args, value.Type)
		}
	default:
		for p := range t.TypeParams().TypeParams() {
			args = append(args, p)
		}
	}

	if len(args) != named.TypeParams().Len() {
		return nil, refuseGenerating("%s takes %d type arguments: write them, as in %s[int]", name, named.TypeParams().Len(), name)
	}

	instance, err := gotypes.Instantiate(nil, named, args, true)
	if err != nil {
		return nil, refuseGenerating("%s cannot be instantiated: %v", name, err)
	}

	return instance, nil
}

// typeNamed returns the type that name stands for in file: one of its package,
// of a package it could import, or one that is predeclared.
func (g *generator) typeNamed(pkg *types.Package, file *types.File, name string) (*gotypes.TypeName, error) {
	var scope *gotypes.Scope

	qualifier, typeName, qualified := strings.CutLast(name, ".")
	if !qualified {
		typeName = name
	}

	switch {
	case !qualified:
		scope = typesPkgOf(pkg, file).Scope()
		if scope.Lookup(typeName) == nil {
			scope = gotypes.Universe
		}
	default:
		imported, err := g.packageNamed(pkg, qualifier)
		if err != nil {
			return nil, err
		}

		scope = imported.Scope()
	}

	found, ok := scope.Lookup(typeName).(*gotypes.TypeName)
	if !ok || qualified && !found.Exported() && found.Pkg() != typesPkgOf(pkg, file) {
		return nil, refuseGenerating("no type %s is found", name)
	}

	return found, nil
}

// packageNamed returns the package that the files of pkg import as name, that
// the workspace has under it, or whose import path it is.
func (g *generator) packageNamed(pkg *types.Package, name string) (*gotypes.Package, error) {
	paths := map[string]bool{}

	for _, f := range packageAllFiles(pkg) {
		for _, spec := range f.AST.Imports {
			p, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}

			if spec.Name != nil && spec.Name.Name == name || spec.Name == nil && path.Base(p) == name {
				paths[p] = true
			}
		}
	}

	if len(paths) == 0 {
		for _, p := range g.ws.Packages {
			if p.Name == name && p.TypesPkg != nil {
				paths[p.ImportPath] = true
			}
		}
	}

	if len(paths) == 0 {
		paths[name] = true
	}

	if len(paths) > 1 {
		return nil, refuseGenerating("%s may be %s: write the import path", name, strings.Join(slices.Sorted(maps.Keys(paths)), " or "))
	}

	return g.packageAt(slices.Collect(maps.Keys(paths))[0])
}

// packageAt returns the package at the import path p.
func (g *generator) packageAt(p string) (*gotypes.Package, error) {
	dir, ok := g.ws.ImportToPath[p]
	if ok && g.ws.Packages[dir] != nil && g.ws.Packages[dir].TypesPkg != nil {
		return g.ws.Packages[dir].TypesPkg, nil
	}

	imported, err := g.parser.Importer().Import(p)
	if err != nil {
		return nil, refuseGenerating("the package %s is not found (one of another module has to be required by go.mod): %v", p, err)
	}

	return imported, nil
}

// typeAt returns the type that the package at the import path p declares as name.
func (g *generator) typeAt(p, name string) (*gotypes.TypeName, error) {
	imported, err := g.packageAt(p)
	if err != nil {
		return nil, err
	}

	found, ok := imported.Scope().Lookup(name).(*gotypes.TypeName)
	if !ok {
		return nil, refuseGenerating("no type %s is found in %s", name, p)
	}

	return found, nil
}
