package analysis

import (
	"cmp"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/types/typeutil"

	"github.com/mamaar/gorefactor/pkg/types"
)

// InterfaceConversions records the methods non-test code can reach through an
// interface value: those a concrete type gets converted to an interface that
// declares them.
type InterfaceConversions struct {
	used map[token.Pos]conversion
}

// KeepsMethod reports whether the method declared at pos is reachable through
// an interface.
func (c *InterfaceConversions) KeepsMethod(pos token.Pos) bool {
	_, ok := c.used[pos]
	return ok
}

// InterfaceUses returns, by the position of a method's name that wanted holds, a
// conversion to an interface that uses the method: those of
// CollectInterfaceConversions and, in test code, those to an interface that
// declares it. Code in the deleted nodes does not count, and a deleted interface
// method no longer declares anything. templates is TemplateNames(ws).
func InterfaceUses(ws *types.Workspace, deleted map[ast.Node]bool, wanted map[token.Pos]bool, templates map[string]bool) map[token.Pos]ImplicitUse {
	uses := make(map[token.Pos]ImplicitUse)
	gone := deletedFields(deleted)

	for pos, c := range collectConversions(ws, deleted, templates).used {
		if wanted[pos] {
			uses[pos] = c.useOf(ws, pos, gone, templates)
		}
	}

	tests := &conversionCollector{used: make(map[token.Pos]conversion), convs: testConversions(ws, deleted), gone: gone}
	for _, c := range tests.convs {
		tests.keepDeclared(c, c.dst.Underlying().(*gotypes.Interface))
	}

	for pos, c := range tests.used {
		_, ok := uses[pos]
		if !ok && wanted[pos] {
			uses[pos] = c.useOf(ws, pos, gone, templates)
		}
	}

	return uses
}

// InterfaceFlow is a value of Src that passes to the interface Dst.
type InterfaceFlow struct {
	Src, Dst gotypes.Type
	At       token.Pos
	// Asserted says that the value goes into some interface at At, and that
	// Dst is only asserted somewhere.
	Asserted bool
}

// InterfaceFlows returns where values pass to interfaces in ws that have a
// method of that name, tests, type arguments and comparisons included. A value
// that goes into any interface and that mayComeOut accepts is also paired with
// each asserted interface it implements.
func InterfaceFlows(ws *types.Workspace, method string, mayComeOut func(gotypes.Type) bool) []InterfaceFlow {
	var flows []InterfaceFlow

	boxed := make(map[gotypes.Type]token.Pos) // the concrete values put in any interface

	b := &conversionCollector{ws: ws, recvParams: make(map[*gotypes.TypeParam]*gotypes.TypeParam)}
	b.flow = func(src, dst gotypes.Type) {
		iface, ok := dst.Underlying().(*gotypes.Interface)
		if !ok {
			return
		}

		if !gotypes.IsInterface(src) && mayComeOut(src) {
			boxed[src] = b.at
		}

		if declaresMethod(iface, method) {
			flows = append(flows, InterfaceFlow{Src: src, Dst: dst, At: b.at})
		}
	}
	allFiles := func(pkg *types.Package) []*types.File {
		return slices.Concat(sortedFiles(pkg.Files), sortedFiles(pkg.TestFiles))
	}

	eachTypedFile(ws, allFiles, func(file *types.File, info *gotypes.Info) {
		b.info = info
		b.collectFile(file)
	})

	for _, a := range b.typeArgs {
		b.at = a.at
		b.add(a.arg, a.param.Constraint())
	}

	// Finding the assertions walks everything again.
	var asserted []assertionSite
	if len(boxed) > 0 {
		asserted = assertionSites(ws, nil, allFiles)
	}

	for _, s := range asserted {
		iface, ok := underlying(s.typ).(*gotypes.Interface)
		if !ok || isTypeParam(s.typ) || !declaresMethod(iface, method) {
			continue
		}

		for src, at := range boxed {
			if gotypes.Implements(src, iface) {
				flows = append(flows, InterfaceFlow{Src: src, Dst: s.typ, At: at, Asserted: true})
			}
		}
	}

	slices.SortStableFunc(flows, func(x, y InterfaceFlow) int { return cmp.Compare(x.At, y.At) })

	return flows
}

func declaresMethod(iface *gotypes.Interface, name string) bool {
	for m := range iface.Methods() {
		if m.Name() == name {
			return true
		}
	}

	return false
}

// compared gives pass the types of the two sides of a comparison that n makes.
func compared(info *gotypes.Info, n ast.Node, pass func(x, y gotypes.Type)) {
	switch n := n.(type) {
	case *ast.BinaryExpr:
		if n.Op == token.EQL || n.Op == token.NEQ {
			pass(info.TypeOf(n.X), info.TypeOf(n.Y))
		}
	case *ast.SwitchStmt:
		if n.Tag == nil {
			break
		}

		for _, clause := range n.Body.List {
			for _, e := range clause.(*ast.CaseClause).List {
				pass(info.TypeOf(e), info.TypeOf(n.Tag))
			}
		}
	}
}

// CollectInterfaceConversions finds every place a type-checked, non-test
// expression becomes an interface value: assignments, call arguments, returns,
// composite literal elements, explicit conversions, channel sends, map keys,
// comparisons, range assignments and arguments passed for a type parameter,
// which need the methods of its constraint. A value of another interface type
// needs the methods its new interface declares.
//
// Ceiling: a conversion to any, or to an interface from outside the workspace,
// keeps the methods named like those of any known interface (callers may assert
// them, as fmt does for Stringer), following fields and elements, pointer
// methods included. An interface passed on that way, or held in such a field or
// element, keeps what was converted to it the same way. A converted type also
// keeps the methods of every interface the workspace asserts to that it implements.
func CollectInterfaceConversions(ws *types.Workspace) *InterfaceConversions {
	return &InterfaceConversions{used: collectConversions(ws, nil, TemplateNames(ws)).used}
}

// collectConversions walks the type-checked, non-test code of ws outside the
// deleted nodes. templates is TemplateNames(ws).
func collectConversions(ws *types.Workspace, deleted map[ast.Node]bool, templates map[string]bool) *conversionCollector {
	b := &conversionCollector{
		ws:          ws,
		deleted:     deleted,
		names:       interfaceMethodNames(ws, deleted, templates),
		gone:        deletedFields(deleted),
		inWorkspace: make(map[string]bool),
		used:        make(map[token.Pos]conversion),
		recvParams:  make(map[*gotypes.TypeParam]*gotypes.TypeParam),
	}
	for _, pkg := range ws.Packages {
		if pkg.TypesPkg != nil {
			b.inWorkspace[pkg.TypesPkg.Path()] = true
		}
	}

	b.asserted = assertedInterfaces(ws, deleted)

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
	// method is set when the conversion keeps a method only because the value
	// reaches an empty or outside interface and some known interface has a
	// method of that name.
	method string
}

// compareConversions orders conversions the same way in every run.
func compareConversions(a, b conversion) int {
	return cmp.Or(cmp.Compare(a.file.Path, b.file.Path), cmp.Compare(a.at, b.at))
}

// useOf describes c as a use of the method whose name is at pos. The methods
// at the positions in gone are deleted; templates is TemplateNames(ws).
func (c conversion) useOf(ws *types.Workspace, pos token.Pos, gone map[token.Pos]bool, templates map[string]bool) ImplicitUse {
	name := gotypes.TypeString(c.dst, (*gotypes.Package).Name)
	reason := "the value converted to the interface " + name + " here may be used through the method"

	if c.method != "" {
		reason = "the value converted to " + name + " here reaches an empty or outside interface, and " + knownNameSource(ws, c.method, gone, templates)

		return ImplicitUse{Pos: c.at, File: c.file, Reason: reason}
	}

	for _, f := range declaredMethods(gotypes.NewMethodSet(c.src), c.dst.Underlying().(*gotypes.Interface), gone) {
		if f.Origin().Pos() == pos {
			reason = "a value is converted to the interface " + name + " here, which needs the method"
		}
	}

	return ImplicitUse{Pos: c.at, File: c.file, Reason: reason}
}

type conversionCollector struct {
	// flow, if set, is given every pair of types a value passes between, and
	// nothing is collected.
	flow func(src, dst gotypes.Type)

	ws          *types.Workspace
	names       map[string]bool
	inWorkspace map[string]bool
	info        *gotypes.Info
	convs       []conversion
	asserted    []*gotypes.Interface
	implements  typeutil.Map   // a converted type to the asserted interfaces it implements
	escaped     []gotypes.Type // interfaces whose values reach a broad conversion
	used        map[token.Pos]conversion
	methodSets  typeutil.MethodSetCache
	deleted     map[ast.Node]bool  // not walked
	gone        map[token.Pos]bool // positions of the names of deleted fields and interface methods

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
		if b.deleted[decl] {
			continue
		}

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
	for _, c := range testConversions(ws, nil) {
		if gotypes.IsInterface(c.src) {
			continue
		}

		for _, f := range declaredMethods(gotypes.NewMethodSet(c.src), c.dst.Underlying().(*gotypes.Interface), nil) {
			method := g.nodes[f.Origin().Pos()]
			if method != nil && !method.test {
				g.addUseAt(c.at, method)
			}
		}
	}
}

// testConversions returns the conversions in the test files of ws outside the
// deleted nodes.
func testConversions(ws *types.Workspace, deleted map[ast.Node]bool) []conversion {
	return conversionsIn(ws, deleted, func(pkg *types.Package) []*types.File { return sortedFiles(pkg.TestFiles) })
}

// conversionsIn returns the conversions in the files of each package that
// files selects, outside the deleted nodes.
func conversionsIn(ws *types.Workspace, deleted map[ast.Node]bool, files func(*types.Package) []*types.File) []conversion {
	b := &conversionCollector{ws: ws, deleted: deleted, recvParams: make(map[*gotypes.TypeParam]*gotypes.TypeParam)}

	for _, pkg := range ws.Packages {
		if pkg.TypesInfo == nil {
			continue
		}

		for _, file := range files(pkg) {
			b.info = pkg.TypesInfo
			if pkg.ExternalTestTypesInfo != nil && file.AST != nil && file.AST.Name.Name != pkg.Name {
				b.info = pkg.ExternalTestTypesInfo
			}

			b.collectFile(file)
		}
	}

	slices.SortStableFunc(b.convs, compareConversions)

	return b.convs
}

// declaredMethods returns the methods of the method set ms that iface declares,
// embedded ones included, except those declared at a position in gone.
func declaredMethods(ms *gotypes.MethodSet, iface *gotypes.Interface, gone map[token.Pos]bool) []*gotypes.Func {
	var out []*gotypes.Func

	for m := range iface.Methods() {
		if gone[m.Origin().Pos()] {
			continue
		}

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
		if b.deleted[n] {
			return false
		}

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
		case *ast.BinaryExpr, *ast.SwitchStmt:
			compared(b.info, n, func(x, y gotypes.Type) {
				b.add(x, y)
				b.add(y, x)
			})
		case *ast.RangeStmt:
			if n.Tok == token.ASSIGN {
				ranged(b.info, n, b.add)
			}
		case *ast.SendStmt:
			ch, ok := underlying(b.info.TypeOf(n.Chan)).(*gotypes.Chan)
			if ok {
				b.add(b.info.TypeOf(n.Value), ch.Elem())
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
	// Values pass to the parameters of the instance.
	if generic != nil && b.flow == nil {
		sig = generic
	}

	params := sig.Params()

	param := func(i int) gotypes.Type {
		switch {
		case sig.Variadic() && i >= params.Len()-1:
			last := params.At(params.Len() - 1).Type()

			slice, ok := last.(*gotypes.Slice)
			if !ok || call.Ellipsis.IsValid() {
				return last
			}

			return slice.Elem()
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

	if b.flow != nil {
		b.flow(src, dst)
		return
	}

	_, ok = dst.Underlying().(*gotypes.Interface)
	if !ok || gotypes.Identical(src, dst) {
		return
	}

	basic, ok := src.(*gotypes.Basic)
	if ok && basic.Kind() == gotypes.UntypedNil {
		return
	}

	b.convs = append(b.convs, conversion{src: src, dst: dst, at: b.at, file: b.file})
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
	slices.SortStableFunc(b.convs, compareConversions)

	for _, c := range b.convs {
		if gotypes.IsInterface(c.src) && b.broad(c.dst) {
			b.escape(c.src)
		}
	}

	for _, a := range b.typeArgs {
		iface, ok := a.param.Constraint().Underlying().(*gotypes.Interface)
		if ok {
			b.keepDeclared(conversion{src: a.arg, dst: a.param.Constraint(), at: a.at, file: a.file}, iface)
		}
	}

	seen := make(map[gotypes.Type]bool)

	for _, c := range b.convs {
		b.keepDeclared(c, c.dst.Underlying().(*gotypes.Interface))

		if gotypes.IsInterface(c.src) {
			continue
		}

		for _, iface := range b.assertedImplementedBy(c.src) {
			b.keepDeclared(c, iface)
		}

		if b.broad(c.dst) {
			b.keepKnown(c, c.src, seen)
		}
	}

	// keepKnown can escape more interfaces while this loop runs.
	for next := 0; next < len(b.escaped); {
		iface := b.escaped[next]
		next++

		for _, c := range b.convs {
			if !gotypes.IsInterface(c.src) && gotypes.Identical(c.dst, iface) {
				b.keepKnown(c, c.src, seen)
			}
		}
	}
}

// assertedImplementedBy returns the asserted interfaces t implements, worked
// out once per type.
func (b *conversionCollector) assertedImplementedBy(t gotypes.Type) []*gotypes.Interface {
	known, ok := b.implements.At(t).([]*gotypes.Interface)
	if ok {
		return known
	}

	var out []*gotypes.Interface

	for _, iface := range b.asserted {
		if gotypes.Implements(t, iface) {
			out = append(out, iface)
		}
	}

	b.implements.Set(t, out)

	return out
}

func (b *conversionCollector) escape(iface gotypes.Type) {
	for _, e := range b.escaped {
		if gotypes.Identical(e, iface) {
			return
		}
	}

	b.escaped = append(b.escaped, iface)
}

// keepDeclared keeps the methods of the type c converts that iface declares.
func (b *conversionCollector) keepDeclared(c conversion, iface *gotypes.Interface) {
	for _, f := range declaredMethods(b.methodSets.MethodSet(c.src), iface, b.gone) {
		b.keep(c, f)
	}
}

// keepKnown keeps the methods of t, which c converts or holds, and of the types
// it holds, whose name a known interface declares, and escapes the interfaces
// it holds.
func (b *conversionCollector) keepKnown(c conversion, t gotypes.Type, seen map[gotypes.Type]bool) {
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
			c.method = method.Obj().Name()
			b.keep(c, method.Obj())
		}
	}

	switch u := t.Underlying().(type) {
	case *gotypes.Pointer:
		b.keepKnown(c, u.Elem(), seen)
	case *gotypes.Slice:
		b.keepKnown(c, u.Elem(), seen)
	case *gotypes.Array:
		b.keepKnown(c, u.Elem(), seen)
	case *gotypes.Chan:
		b.keepKnown(c, u.Elem(), seen)
	case *gotypes.Map:
		b.keepKnown(c, u.Key(), seen)
		b.keepKnown(c, u.Elem(), seen)
	case *gotypes.Struct:
		for f := range u.Fields() {
			b.keepKnown(c, f.Type(), seen)
		}
	}
}

// keep records c as a use of the method obj, unless an earlier one is known.
func (b *conversionCollector) keep(c conversion, obj gotypes.Object) {
	f, ok := obj.(*gotypes.Func)
	if !ok {
		return
	}

	pos := f.Origin().Pos()

	_, seen := b.used[pos]
	if !seen {
		b.used[pos] = c
	}
}

// deletedFields returns the positions of the names of the fields in the
// deleted nodes: struct fields and interface methods.
func deletedFields(deleted map[ast.Node]bool) map[token.Pos]bool {
	gone := make(map[token.Pos]bool)

	for n := range deleted {
		ast.Inspect(n, func(n ast.Node) bool {
			field, ok := n.(*ast.Field)
			if ok {
				for _, name := range field.Names {
					gone[name.Pos()] = true
				}
			}

			return true
		})
	}

	return gone
}

// knownNameSource says why a method called name counts as one that may be
// called through an interface: the named interface of the workspace or of an
// import that declares one (not one of the deleted at the positions in gone), a
// template that selects the name (templates holds them), or the name being
// well known.
func knownNameSource(ws *types.Workspace, name string, gone map[token.Pos]bool, templates map[string]bool) string {
	has := func(tn *gotypes.TypeName) bool {
		iface, ok := tn.Type().Underlying().(*gotypes.Interface)
		if !ok {
			return false
		}

		for m := range iface.Methods() {
			if m.Name() == name && !gone[m.Origin().Pos()] {
				return true
			}
		}

		return false
	}
	declaring := func(pkgs []*gotypes.Package, label func(*gotypes.Package) string) string {
		for _, pkg := range pkgs {
			for _, n := range pkg.Scope().Names() {
				tn, ok := pkg.Scope().Lookup(n).(*gotypes.TypeName)
				if ok && has(tn) {
					return "the interface " + label(pkg) + "." + tn.Name() + " has a method named " + name
				}
			}
		}

		return ""
	}

	var own []*gotypes.Package
	for _, key := range slices.Sorted(maps.Keys(ws.Packages)) {
		own = append(own, ws.Packages[key].TypesPkg)
	}

	for _, key := range slices.Sorted(maps.Keys(ws.Packages)) {
		own = append(own, ws.Packages[key].ExternalTestTypesPkg)
	}

	own = slices.DeleteFunc(own, func(p *gotypes.Package) bool { return p == nil })

	imported := importedPackages(ws)
	slices.SortFunc(imported, func(a, b *gotypes.Package) int { return cmp.Compare(a.Path(), b.Path()) })

	// The interfaces of internal packages are named last.
	public := slices.DeleteFunc(slices.Clone(imported), func(p *gotypes.Package) bool { return strings.Contains("/"+p.Path()+"/", "/internal/") })

	for _, from := range []struct {
		pkgs  []*gotypes.Package
		label func(*gotypes.Package) string
	}{{own, func(p *gotypes.Package) string { return strings.TrimSuffix(p.Name(), "_test") }}, {public, (*gotypes.Package).Path}, {imported, (*gotypes.Package).Path}} {
		found := declaring(from.pkgs, from.label)
		if found != "" {
			return found
		}
	}

	switch {
	case templates[name]:
		return "a template selects the name " + name
	case slices.Contains(wellKnownMethodNames, name) || slices.Contains([]string{"Is", "As", "Unwrap"}, name):
		return name + " is a well-known name that the standard library calls through interfaces or finds by reflection"
	}

	return "an interface type of the workspace or of an imported package has a method named " + name
}
