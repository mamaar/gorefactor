// Package unused finds declarations that nothing uses.
package unused

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/testvariant"
)

// Analyzer reports unexported constants, variables, types, functions, methods
// and struct fields that no used declaration refers to.
var Analyzer = &analysis.Analyzer{
	Name: "unused",
	Doc:  "detects unused constants, variables, types, functions and fields",
	Run:  run,
}

type graph struct {
	pass *analysis.Pass
	// uses maps a declaration to what it refers to. Under nil is what is used
	// in any case.
	uses map[types.Object][]types.Object
	// declared lists what can be reported, in source order.
	declared []types.Object
	// within maps a field to its type, and a local declaration to its function.
	within map[types.Object]types.Object
	types  []*types.TypeName // neither interfaces nor aliases
	ifaces []*types.Interface
}

func run(pass *analysis.Pass) (any, error) {
	if testvariant.Pending(pass) {
		return nil, nil //nolint:nilnil // an analyzer without a result
	}

	g := &graph{
		pass:   pass,
		uses:   make(map[types.Object][]types.Object),
		within: make(map[types.Object]types.Object),
	}

	for _, file := range pass.Files {
		g.file(file)
	}

	g.interfaces()
	g.report()

	return nil, nil //nolint:nilnil // an analyzer without a result
}

func (g *graph) edge(from, to types.Object) {
	g.uses[from] = append(g.uses[from], to)
}

// declare adds a declaration to report unless used. Package-level exported ones
// are used.
func (g *graph) declare(id *ast.Ident) types.Object {
	obj := g.pass.TypesInfo.Defs[id]
	if obj == nil || id.Name == "_" {
		return nil
	}

	g.declared = append(g.declared, obj)

	if obj.Parent() == g.pass.Pkg.Scope() && obj.Exported() {
		g.edge(nil, obj)
	}

	return obj
}

func (g *graph) file(file *ast.File) {
	generated := ast.IsGenerated(file)
	named := rootNames(file)

	for _, decl := range file.Decls {
		before := len(g.declared)

		switch decl := decl.(type) {
		case *ast.FuncDecl:
			g.function(decl)

			if named[decl.Name.Name] && decl.Recv == nil {
				g.edge(nil, g.pass.TypesInfo.Defs[decl.Name])
			}
		case *ast.GenDecl:
			g.genDecl(nil, decl)
		}

		// What a generator wrote is not ours to remove.
		if generated {
			for _, obj := range g.declared[before:] {
				g.edge(nil, obj)
			}
		}
	}
}

// rootNames returns the functions that directives of file make callable from
// outside the package.
func rootNames(file *ast.File) map[string]bool {
	names := make(map[string]bool)

	for _, group := range file.Comments {
		for _, comment := range group.List {
			fields := strings.Fields(comment.Text)
			if len(fields) > 1 && (fields[0] == "//go:linkname" || fields[0] == "//export") {
				names[fields[1]] = true
			}
		}
	}

	return names
}

func (g *graph) function(decl *ast.FuncDecl) {
	var obj types.Object

	switch name := decl.Name.Name; {
	case decl.Recv == nil && (name == "init" || name == "main" && g.pass.Pkg.Name() == "main"):
		// The runtime calls it.
	default:
		obj = g.declare(decl.Name)
	}

	if decl.Recv != nil && obj != nil {
		if recv := receiverType(obj); recv != nil && obj.Exported() {
			g.edge(recv, obj)
		}
	}

	g.walk(obj, decl)
}

func receiverType(method types.Object) types.Object {
	t := types.Unalias(method.(*types.Func).Signature().Recv().Type())
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}

	if named, ok := t.(*types.Named); ok {
		return named.Obj()
	}

	return nil
}

// genDecl adds the declarations of decl, which lies in the function fn, if not
// nil.
func (g *graph) genDecl(fn types.Object, decl *ast.GenDecl) {
	var group []types.Object // constants between blank lines

	end := 0

	for _, spec := range decl.Specs {
		switch spec := spec.(type) {
		case *ast.ValueSpec:
			if decl.Tok == token.VAR && fn != nil {
				g.walk(fn, spec)

				continue
			}

			if decl.Tok == token.CONST && g.line(spec.Pos()) > end+1 {
				g.tie(group)
				group = nil
			}

			end = g.line(spec.End())
			group = append(group, g.values(fn, spec)...)
		case *ast.TypeSpec:
			g.typeSpec(fn, spec)
		}
	}

	if decl.Tok == token.CONST {
		g.tie(group)
	}
}

func (g *graph) line(pos token.Pos) int {
	return g.pass.Fset.PositionFor(pos, false).Line
}

// tie makes the use of one object the use of all.
func (g *graph) tie(group []types.Object) {
	for i, obj := range group {
		g.edge(obj, group[(i+1)%len(group)])
	}
}

func (g *graph) values(fn types.Object, spec *ast.ValueSpec) []types.Object {
	var objs []types.Object

	for i, name := range spec.Names {
		obj := g.declare(name)
		if obj != nil {
			objs = append(objs, obj)
		}

		if obj != nil && fn != nil {
			g.within[obj] = fn
		}

		if spec.Type != nil {
			g.walk(obj, spec.Type)
		}

		switch {
		case len(spec.Values) == len(spec.Names):
			g.walk(obj, spec.Values[i])
		default:
			for _, value := range spec.Values {
				g.walk(obj, value)
			}
		}
	}

	return objs
}

func (g *graph) typeSpec(fn types.Object, spec *ast.TypeSpec) {
	obj, ok := g.declare(spec.Name).(*types.TypeName)
	if !ok {
		return
	}

	if fn != nil {
		g.within[obj] = fn
	}

	if !obj.IsAlias() && !types.IsInterface(obj.Type()) {
		g.types = append(g.types, obj)
	}

	if spec.TypeParams != nil {
		g.walk(obj, spec.TypeParams)
	}

	st, ok := spec.Type.(*ast.StructType)
	if !ok {
		g.walk(obj, spec.Type)

		return
	}

	for _, field := range st.Fields.List {
		names := field.Names
		if names == nil {
			names = []*ast.Ident{embeddedName(field.Type)}
		}

		for _, name := range names {
			v := g.declare(name)
			if v == nil {
				g.walk(obj, field.Type)

				continue
			}

			g.within[v] = obj
			if v.Exported() || field.Names == nil && hasExported(v.Type()) || isNoCopy(v.Type()) {
				g.edge(obj, v)
			}

			g.walk(v, field.Type)
		}
	}
}

// embeddedName returns the identifier that names an embedded field.
func embeddedName(e ast.Expr) *ast.Ident {
	switch e := e.(type) {
	case *ast.StarExpr:
		return embeddedName(e.X)
	case *ast.IndexExpr:
		return embeddedName(e.X)
	case *ast.IndexListExpr:
		return embeddedName(e.X)
	case *ast.SelectorExpr:
		return e.Sel
	}

	id, _ := e.(*ast.Ident)

	return id
}

// hasExported reports whether embedding t promotes an exported field or method.
func hasExported(t types.Type) bool {
	if _, ok := t.Underlying().(*types.Pointer); !ok && !types.IsInterface(t) {
		t = types.NewPointer(t)
	}

	for method := range types.NewMethodSet(t).Methods() {
		if method.Obj().Exported() {
			return true
		}
	}

	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}

	if st, ok := t.Underlying().(*types.Struct); ok {
		for field := range st.Fields() {
			if field.Exported() || field.Embedded() && hasExported(field.Type()) {
				return true
			}
		}
	}

	return false
}

// isNoCopy reports whether t is an empty struct that marks what holds it as not
// to be copied.
func isNoCopy(t types.Type) bool {
	st, ok := t.Underlying().(*types.Struct)
	if !ok || st.NumFields() > 0 {
		return false
	}

	methods := types.NewMethodSet(types.NewPointer(t))

	return methods.Lookup(nil, "Lock") != nil && methods.Lookup(nil, "Unlock") != nil
}

func (g *graph) inTest(obj types.Object) bool {
	return strings.HasSuffix(g.pass.Fset.PositionFor(obj.Pos(), false).Filename, "_test.go")
}

// walk records what owner refers to in n.
func (g *graph) walk(owner types.Object, n ast.Node) {
	info := g.pass.TypesInfo

	// Assigning to a variable is no use of it, except in a test, which does so to
	// keep the compiler from dropping the work.
	targets := make(map[*ast.Ident]bool)
	target := func(e ast.Expr) {
		if id, ok := e.(*ast.Ident); ok {
			targets[id] = true
		}
	}

	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				target(lhs)
			}
		case *ast.IncDecStmt:
			target(n.X)
		case *ast.Ident:
			if obj := info.Uses[n]; obj != nil && obj.Pkg() == g.pass.Pkg && (!targets[n] || g.inTest(obj)) {
				g.edge(owner, origin(obj))
			}
		case *ast.SelectorExpr:
			if s := info.Selections[n]; s != nil {
				g.path(owner, s.Recv(), s.Index())
			}
		case *ast.CompositeLit:
			g.literal(owner, n)
		case *ast.CallExpr:
			if len(n.Args) == 1 && info.Types[n.Fun].IsType() {
				g.conversion(owner, info.TypeOf(n.Args[0]), info.Types[n.Fun].Type)
			}
		case *ast.DeclStmt:
			g.genDecl(owner, n.Decl.(*ast.GenDecl))

			return false
		}

		return true
	})
}

func origin(obj types.Object) types.Object {
	switch obj := obj.(type) {
	case *types.Func:
		return obj.Origin()
	case *types.Var:
		return obj.Origin()
	}

	return obj
}

// structOf returns the struct that t is or points to, or nil.
func structOf(t types.Type) *types.Struct {
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}

	st, _ := t.Underlying().(*types.Struct)

	return st
}

// path records the use of the embedded fields that lead to a selection.
func (g *graph) path(owner types.Object, recv types.Type, index []int) {
	for _, i := range index[:len(index)-1] {
		st := structOf(recv)
		if st == nil {
			return
		}

		g.edge(owner, st.Field(i).Origin())
		recv = st.Field(i).Type()
	}
}

// literal records that a literal without keys sets every field.
func (g *graph) literal(owner types.Object, lit *ast.CompositeLit) {
	if len(lit.Elts) == 0 {
		return
	}

	if _, keyed := lit.Elts[0].(*ast.KeyValueExpr); keyed {
		return
	}

	if st := structOf(g.pass.TypesInfo.TypeOf(lit)); st != nil {
		for field := range st.Fields() {
			g.edge(owner, field.Origin())
		}
	}
}

// conversion records that the fields of two structs converted into each other
// are the same, and that unsafe code may read any field.
func (g *graph) conversion(owner types.Object, from, to types.Type) {
	unsafePointer := types.Typ[types.UnsafePointer]
	if to == unsafePointer {
		g.allFields(owner, from, make(map[*types.Struct]bool))
	}

	if from == unsafePointer {
		g.allFields(owner, to, make(map[*types.Struct]bool))
	}

	a, b := structOf(from), structOf(to)
	if a == nil || b == nil || a.NumFields() != b.NumFields() {
		return
	}

	for i := range a.NumFields() {
		g.tie([]types.Object{a.Field(i).Origin(), b.Field(i).Origin()})
	}
}

func (g *graph) allFields(owner types.Object, t types.Type, seen map[*types.Struct]bool) {
	st := structOf(t)
	if st == nil || seen[st] {
		return
	}

	seen[st] = true

	for field := range st.Fields() {
		g.edge(owner, field.Origin())
		g.allFields(owner, field.Type(), seen)
	}
}

func (g *graph) addInterface(t types.Type) {
	if t == nil {
		return
	}

	if iface, ok := t.Underlying().(*types.Interface); ok && iface.NumMethods() > 0 {
		g.ifaces = append(g.ifaces, iface)
	}
}

// interfaces records that a type uses the methods by which it implements an
// interface of the package.
func (g *graph) interfaces() {
	for _, tv := range g.pass.TypesInfo.Types {
		g.addInterface(tv.Type)
	}

	// The interfaces a generic function asks for once instantiated.
	for _, inst := range g.pass.TypesInfo.Instances {
		if sig, ok := inst.Type.(*types.Signature); ok {
			for param := range sig.Params().Variables() {
				g.addInterface(param.Type())
			}
		}
	}

	for _, name := range g.types {
		named, ok := name.Type().(*types.Named)
		if !ok {
			continue
		}

		ptr := types.NewPointer(named)

		for _, iface := range g.ifaces {
			// A generic type is not instantiated, so go by the names.
			if named.TypeParams().Len() == 0 && !types.Implements(ptr, iface) {
				continue
			}

			for method := range iface.Methods() {
				obj, index, _ := types.LookupFieldOrMethod(ptr, false, g.pass.Pkg, method.Name())
				if fn, ok := obj.(*types.Func); ok {
					g.path(name, named, index)
					g.edge(name, fn.Origin())
				}
			}
		}
	}
}

func (g *graph) report() {
	used := make(map[types.Object]bool)
	queue := []types.Object{nil}

	for len(queue) > 0 {
		from := queue[len(queue)-1]
		queue = queue[:len(queue)-1]

		for _, to := range g.uses[from] {
			if to != nil && !used[to] {
				used[to] = true
				queue = append(queue, to)
			}
		}
	}

	for _, obj := range g.declared {
		// The fields of an unused type, and the locals of an unused function, go
		// with it.
		if outer := g.within[obj]; used[obj] || outer != nil && !used[outer] {
			continue
		}

		g.pass.Reportf(obj.Pos(), "%s is unused", g.describe(obj))
	}
}

func (g *graph) describe(obj types.Object) string {
	switch obj := obj.(type) {
	case *types.Const:
		return "const " + obj.Name()
	case *types.TypeName:
		return "type " + obj.Name()
	case *types.Var:
		if obj.IsField() {
			return "field " + obj.Name()
		}

		return "var " + obj.Name()
	}

	recv := obj.(*types.Func).Signature().Recv()
	if recv == nil {
		return "func " + obj.Name()
	}

	name := types.TypeString(recv.Type(), types.RelativeTo(g.pass.Pkg))
	if strings.HasPrefix(name, "*") {
		name = "(" + name + ")"
	}

	return "func " + name + "." + obj.Name()
}
