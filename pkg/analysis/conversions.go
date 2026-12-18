package analysis

import (
	"go/ast"
	"go/token"
	gotypes "go/types"

	"github.com/mamaar/gorefactor/pkg/types"
)

// InterfaceConversions records the methods non-test code can reach through an
// interface value: those a concrete type gets converted to an interface that
// declares them.
type InterfaceConversions struct {
	used map[token.Pos]bool
}

// KeepsMethod reports whether the method declared at pos is reachable through
// an interface.
func (c *InterfaceConversions) KeepsMethod(pos token.Pos) bool { return c.used[pos] }

// CollectInterfaceConversions finds every place a type-checked, non-test
// expression of a concrete type becomes an interface value: assignments, call
// arguments, returns, composite literal elements, explicit conversions, channel
// sends, map keys and arguments passed for a type parameter.
//
// Ceiling: a conversion to any, or to an interface from outside the workspace,
// keeps the methods named like those of any known interface (callers may assert
// them, as fmt does for Stringer), following fields and elements, pointer
// methods included. An interface passed on that way, or held in such a field or
// element, keeps what was converted to it the same way. A converted type also
// keeps the methods of every interface the workspace asserts to that it implements.
func CollectInterfaceConversions(ws *types.Workspace) *InterfaceConversions {
	return &InterfaceConversions{used: collectConversions(ws).used}
}

// collectConversions walks the type-checked, non-test code of ws.
func collectConversions(ws *types.Workspace) *conversionCollector {
	b := &conversionCollector{
		ws:          ws,
		names:       interfaceMethodNames(ws),
		inWorkspace: make(map[string]bool),
		used:        make(map[token.Pos]bool),
		recvParams:  make(map[*gotypes.TypeParam]*gotypes.TypeParam),
	}
	for _, pkg := range ws.Packages {
		if pkg.TypesPkg != nil {
			b.inWorkspace[pkg.TypesPkg.Path()] = true
		}
	}

	for _, pkg := range ws.Packages {
		if pkg.TypesInfo != nil {
			b.collectPackage(pkg)
		}
	}

	b.resolve()

	return b
}

type conversion struct {
	src, dst gotypes.Type
	at       token.Pos
	file     *types.File
}

type conversionCollector struct {
	ws          *types.Workspace
	names       map[string]bool
	inWorkspace map[string]bool
	info        *gotypes.Info
	convs       []conversion
	asserted    []*gotypes.Interface
	escaped     []gotypes.Type // interfaces whose values reach a broad conversion
	used        map[token.Pos]bool

	file *types.File // being walked
	at   token.Pos   // of the node being visited

	entries    []typeEntry
	typeArgs   []typeArgument
	recvParams map[*gotypes.TypeParam]*gotypes.TypeParam // a method's to its receiver type's
}

func (b *conversionCollector) collectPackage(pkg *types.Package) {
	b.info = pkg.TypesInfo
	for _, file := range pkg.Files {
		b.collectFile(file)
	}
}

func (b *conversionCollector) collectFile(file *types.File) {
	if file.AST == nil {
		return
	}

	b.file = file

	for _, decl := range file.AST.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok {
			b.linkReceiver(fn)
		}

		if !ok || fn.Body == nil {
			b.walk(decl, nil)
			continue
		}

		b.walk(fn.Body, resultsOf(b.info.TypeOf(fn.Name)))
	}
}

// addTestConversions adds, for each place test code converts a concrete type
// to an interface, a use of the non-test methods the interface declares: the
// tests do not compile without them.
func (g *usageGraph) addTestConversions(ws *types.Workspace) {
	b := &conversionCollector{ws: ws, recvParams: make(map[*gotypes.TypeParam]*gotypes.TypeParam)}

	for _, pkg := range ws.Packages {
		if pkg.TypesInfo == nil {
			continue
		}

		for _, file := range pkg.TestFiles {
			b.info = pkg.TypesInfo
			if pkg.ExternalTestTypesInfo != nil && file.AST != nil && file.AST.Name.Name != pkg.Name {
				b.info = pkg.ExternalTestTypesInfo
			}

			b.collectFile(file)
		}
	}

	for _, c := range b.convs {
		if gotypes.IsInterface(c.src) {
			continue
		}

		for _, f := range declaredMethods(c.src, c.dst.Underlying().(*gotypes.Interface)) {
			method := g.nodes[f.Origin().Pos()]
			if method != nil && !method.test {
				g.addUseAt(c.at, method)
			}
		}
	}
}

// declaredMethods returns the methods of src that iface declares, embedded
// ones included.
func declaredMethods(src gotypes.Type, iface *gotypes.Interface) []*gotypes.Func {
	var out []*gotypes.Func

	ms := gotypes.NewMethodSet(src)
	for m := range iface.Methods() {
		sel := ms.Lookup(m.Pkg(), m.Name())
		if sel == nil {
			continue
		}

		f, ok := sel.Obj().(*gotypes.Func)
		if ok {
			out = append(out, f)
		}
	}

	return out
}

func resultsOf(t gotypes.Type) *gotypes.Tuple {
	sig, ok := underlying(t).(*gotypes.Signature)
	if !ok {
		return nil
	}

	return sig.Results()
}

// walk records the conversions under root; results are those of the enclosing function.
func (b *conversionCollector) walk(root ast.Node, results *gotypes.Tuple) {
	ast.Inspect(root, func(n ast.Node) bool {
		if n != nil {
			b.at = n.Pos()
		}

		switch n := n.(type) {
		case *ast.Ident:
			b.instantiated(n)
		case *ast.FuncLit:
			b.walk(n.Body, resultsOf(b.info.TypeOf(n)))
			return false
		case *ast.AssignStmt:
			if n.Tok != token.ASSIGN && n.Tok != token.DEFINE {
				break
			}

			srcs := b.sources(n.Rhs)
			if len(srcs) == len(n.Lhs) {
				for i, src := range srcs {
					b.add(src, b.info.TypeOf(n.Lhs[i]))
				}
			}
		case *ast.ValueSpec:
			if n.Type != nil {
				declared := b.info.TypeOf(n.Type)
				for _, src := range b.sources(n.Values) {
					b.add(src, declared)
				}
			}
		case *ast.CallExpr:
			b.call(n)
		case *ast.ReturnStmt:
			if results == nil {
				break
			}

			srcs := b.sources(n.Results)
			if len(srcs) == results.Len() {
				for i, src := range srcs {
					b.add(src, results.At(i).Type())
				}
			}
		case *ast.CompositeLit:
			b.compositeLit(n)
		case *ast.SendStmt:
			ch, ok := underlying(b.info.TypeOf(n.Chan)).(*gotypes.Chan)
			if ok {
				b.add(b.info.TypeOf(n.Value), ch.Elem())
			}
		case *ast.TypeAssertExpr:
			b.assert(n.Type)
		case *ast.CaseClause:
			for _, e := range n.List {
				b.assert(e)
			}
		case *ast.IndexListExpr:
			b.outsideTypeArguments(n.X, n.Indices)
		case *ast.IndexExpr:
			b.outsideTypeArguments(n.X, []ast.Expr{n.Index})

			m, ok := underlying(b.info.TypeOf(n.X)).(*gotypes.Map)
			if ok {
				b.add(b.info.TypeOf(n.Index), m.Key())
			}
		}

		return true
	})
}

// assert records the interface a type assertion or type switch case names.
func (b *conversionCollector) assert(typ ast.Expr) {
	t := b.info.TypeOf(typ)
	if t != nil && gotypes.IsInterface(t) {
		b.asserted = append(b.asserted, t.Underlying().(*gotypes.Interface))
	}
}

func underlying(t gotypes.Type) gotypes.Type {
	if t == nil {
		return nil
	}

	return t.Underlying()
}

func (b *conversionCollector) call(call *ast.CallExpr) {
	tv := b.info.Types[call.Fun]
	if tv.IsType() {
		if len(call.Args) == 1 {
			b.add(b.info.TypeOf(call.Args[0]), tv.Type)
			b.convertValue(call.Args[0], tv.Type)
		}

		return
	}

	sig, ok := underlying(tv.Type).(*gotypes.Signature)
	if !ok {
		return
	}
	// A generic callee's declared parameters name the type parameters, whose
	// constraints the arguments are converted to; the instantiated ones do not.
	generic := b.genericCallee(call.Fun)
	if generic != nil {
		sig = generic
	}

	params := sig.Params()

	param := func(i int) gotypes.Type {
		switch {
		case sig.Variadic() && i >= params.Len()-1:
			slice, ok := params.At(params.Len() - 1).Type().(*gotypes.Slice)
			if ok && !call.Ellipsis.IsValid() {
				return slice.Elem()
			}
		case i < params.Len():
			return params.At(i).Type()
		}

		return nil
	}

	for i, src := range b.sources(call.Args) {
		b.add(src, param(i))
	}
}

// genericCallee returns the declared signature of the generic function fun
// calls, and records explicit type arguments against its constraints.
func (b *conversionCollector) genericCallee(fun ast.Expr) *gotypes.Signature {
	var typeArgs []ast.Expr

	switch f := fun.(type) {
	case *ast.IndexExpr:
		fun, typeArgs = f.X, []ast.Expr{f.Index}
	case *ast.IndexListExpr:
		fun, typeArgs = f.X, f.Indices
	}
	var id *ast.Ident

	switch f := fun.(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	default:
		return nil
	}

	callee, ok := b.info.Uses[id].(*gotypes.Func)
	if !ok {
		return nil
	}

	sig, ok := callee.Type().(*gotypes.Signature)
	if !ok || sig.TypeParams().Len() == 0 {
		return nil
	}

	for i, arg := range typeArgs {
		if i < sig.TypeParams().Len() {
			b.add(b.info.TypeOf(arg), sig.TypeParams().At(i).Constraint())
		}
	}

	return sig
}

func (b *conversionCollector) compositeLit(lit *ast.CompositeLit) {
	t := b.info.TypeOf(lit)

	ptr, ok := underlying(t).(*gotypes.Pointer)
	if ok {
		t = ptr.Elem()
	}

	switch u := underlying(t).(type) {
	case *gotypes.Struct:
		for i, elt := range lit.Elts {
			field, value := structElement(u, i, elt)
			if field != nil {
				b.add(b.info.TypeOf(value), field.Type())
			}
		}
	case *gotypes.Slice:
		b.addElements(lit, u.Elem())
	case *gotypes.Array:
		b.addElements(lit, u.Elem())
	case *gotypes.Map:
		for _, elt := range lit.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if ok {
				b.add(b.info.TypeOf(kv.Key), u.Key())
				b.add(b.info.TypeOf(kv.Value), u.Elem())
			}
		}
	}
}

func (b *conversionCollector) addElements(lit *ast.CompositeLit, elem gotypes.Type) {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if ok {
			elt = kv.Value
		}

		b.add(b.info.TypeOf(elt), elem)
	}
}

// structElement returns the field of s that the i-th literal element sets, and its value.
func structElement(s *gotypes.Struct, i int, elt ast.Expr) (*gotypes.Var, ast.Expr) {
	kv, ok := elt.(*ast.KeyValueExpr)
	if !ok {
		if i < s.NumFields() {
			return s.Field(i), elt
		}

		return nil, nil
	}

	key, ok := kv.Key.(*ast.Ident)
	if !ok {
		return nil, nil
	}

	for f := range s.Fields() {
		if f.Name() == key.Name {
			return f, kv.Value
		}
	}

	return nil, nil
}

// sources returns the element types of exprs when it is one tuple-typed
// expression (a multi-value call or a comma-ok expression), else the type of each.
func (b *conversionCollector) sources(exprs []ast.Expr) []gotypes.Type {
	if len(exprs) == 1 {
		tuple, ok := b.info.TypeOf(exprs[0]).(*gotypes.Tuple)
		if ok {
			srcs := make([]gotypes.Type, tuple.Len())
			for i := range srcs {
				srcs[i] = tuple.At(i).Type()
			}

			return srcs
		}
	}

	srcs := make([]gotypes.Type, len(exprs))
	for i, e := range exprs {
		srcs[i] = b.info.TypeOf(e)
	}

	return srcs
}

func (b *conversionCollector) add(src, dst gotypes.Type) {
	if src == nil || dst == nil {
		return
	}

	_, ok := src.(*gotypes.Tuple)
	if ok {
		return
	}

	_, ok = dst.Underlying().(*gotypes.Interface)
	if ok {
		b.convs = append(b.convs, conversion{src, dst, b.at, b.file})
	}
}

// broad reports whether dst is any or an interface from outside the workspace.
func (b *conversionCollector) broad(dst gotypes.Type) bool {
	if dst.Underlying().(*gotypes.Interface).NumMethods() == 0 {
		return true
	}

	named, ok := gotypes.Unalias(dst).(*gotypes.Named)

	return ok && (named.Obj().Pkg() == nil || !b.inWorkspace[named.Obj().Pkg().Path()])
}

// resolve turns the collected conversions into used methods.
func (b *conversionCollector) resolve() {
	for _, c := range b.convs {
		if gotypes.IsInterface(c.src) && b.broad(c.dst) {
			b.escape(c.src)
		}
	}

	seen := make(map[gotypes.Type]bool)

	for _, c := range b.convs {
		if gotypes.IsInterface(c.src) {
			continue
		}

		b.keepDeclared(c.src, c.dst.Underlying().(*gotypes.Interface))

		for _, iface := range b.asserted {
			if gotypes.Implements(c.src, iface) {
				b.keepDeclared(c.src, iface)
			}
		}

		if b.broad(c.dst) {
			b.keepKnown(c.src, seen)
		}
	}

	// keepKnown can escape more interfaces while this loop runs.
	for next := 0; next < len(b.escaped); {
		iface := b.escaped[next]
		next++

		for _, c := range b.convs {
			if !gotypes.IsInterface(c.src) && gotypes.Identical(c.dst, iface) {
				b.keepKnown(c.src, seen)
			}
		}
	}
}

func (b *conversionCollector) escape(iface gotypes.Type) {
	for _, e := range b.escaped {
		if gotypes.Identical(e, iface) {
			return
		}
	}

	b.escaped = append(b.escaped, iface)
}

// keepDeclared keeps the methods of src that iface declares.
func (b *conversionCollector) keepDeclared(src gotypes.Type, iface *gotypes.Interface) {
	for _, f := range declaredMethods(src, iface) {
		b.keep(f)
	}
}

// keepKnown keeps the methods of t, and of the types it holds, whose name a
// known interface declares, and escapes the interfaces it holds.
func (b *conversionCollector) keepKnown(t gotypes.Type, seen map[gotypes.Type]bool) {
	if seen[t] {
		return
	}

	seen[t] = true

	ms := gotypes.NewMethodSet(t)
	if gotypes.IsInterface(t) {
		b.escape(t)
	} else if _, ok := t.Underlying().(*gotypes.Pointer); !ok {
		// Reflection decodes into addressable fields and elements, whose method set is the pointer's.
		ms = gotypes.NewMethodSet(gotypes.NewPointer(t))
	}

	for method := range ms.Methods() {
		if b.names[method.Obj().Name()] {
			b.keep(method.Obj())
		}
	}

	switch u := t.Underlying().(type) {
	case *gotypes.Pointer:
		b.keepKnown(u.Elem(), seen)
	case *gotypes.Slice:
		b.keepKnown(u.Elem(), seen)
	case *gotypes.Array:
		b.keepKnown(u.Elem(), seen)
	case *gotypes.Chan:
		b.keepKnown(u.Elem(), seen)
	case *gotypes.Map:
		b.keepKnown(u.Key(), seen)
		b.keepKnown(u.Elem(), seen)
	case *gotypes.Struct:
		for f := range u.Fields() {
			b.keepKnown(f.Type(), seen)
		}
	}
}

func (b *conversionCollector) keep(obj gotypes.Object) {
	f, ok := obj.(*gotypes.Func)
	if ok {
		b.used[f.Origin().Pos()] = true
	}
}
