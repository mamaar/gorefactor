package analysis

import (
	"go/ast"
	"go/token"
	gotypes "go/types"
	"slices"

	"github.com/mamaar/gorefactor/pkg/types"
)

// FieldLinks groups the fields of a workspace that Go requires to share a name:
// those of different struct types, identical, between which values pass.
type FieldLinks struct {
	parent  map[token.Pos]token.Pos       // of the union, by the position that declares a field
	fields  map[token.Pos]*gotypes.Var    // one of the fields declared there
	structs map[token.Pos]*gotypes.Struct // a struct type that holds it

	seen     map[[2]gotypes.Type]bool
	boxed    []gotypes.Type // types a value of which becomes an interface value
	asserted []gotypes.Type // types an interface value is asserted to
}

// LinkFields reads where values pass between types in the type-checked files of ws.
// Ceiling: not through reflect or unsafe, nor through what a generic body makes
// of its type parameters.
func LinkFields(ws *types.Workspace) *FieldLinks {
	l := &FieldLinks{
		parent: make(map[token.Pos]token.Pos), fields: make(map[token.Pos]*gotypes.Var),
		structs: make(map[token.Pos]*gotypes.Struct), seen: make(map[[2]gotypes.Type]bool),
	}
	b := &conversionCollector{ws: ws, recvParams: make(map[*gotypes.TypeParam]*gotypes.TypeParam), flow: l.pass}

	for _, pkg := range ws.Packages {
		for _, group := range [][]*types.File{sortedFiles(pkg.Files), sortedFiles(pkg.TestFiles)} {
			for _, file := range group {
				info := checkedInfo(pkg, file)
				if info == nil {
					continue
				}

				b.info = info
				b.collectFile(file)
				l.collect(info, file.AST)
			}
		}
	}

	for _, a := range b.typeArgs {
		l.instantiate(a.arg, a.param.Constraint())
	}

	l.unbox()

	return l
}

// unbox pairs what went into an interface with what it can come out as: an
// identical type, or an interface it implements.
func (l *FieldLinks) unbox() {
	// Only these can lead to a struct's fields.
	l.asserted = slices.DeleteFunc(l.asserted, func(t gotypes.Type) bool { return !writesStruct(t) })

	// Pairing can box more.
	for i := 0; i < len(l.boxed); i++ {
		for _, to := range l.asserted {
			from := l.boxed[i]

			iface, ok := to.Underlying().(*gotypes.Interface)
			if gotypes.Identical(from, to) || ok && gotypes.Implements(from, iface) {
				l.pass(from, to)
			}
		}
	}
}

// writesStruct reports whether t is, or is composed of, an unnamed struct,
// the methods of an interface included.
func writesStruct(t gotypes.Type) bool {
	seen := make(map[gotypes.Type]bool)

	var in func(gotypes.Type) bool

	in = func(t gotypes.Type) bool {
		t = gotypes.Unalias(t)
		if seen[t] {
			return false
		}

		seen[t] = true

		switch t := t.(type) {
		case *gotypes.Struct:
			return true
		case *gotypes.Named:
			iface, ok := t.Underlying().(*gotypes.Interface)
			return ok && in(iface) || slices.ContainsFunc(slices.Collect(t.TypeArgs().Types()), in)
		case *gotypes.Map:
			return in(t.Key()) || in(t.Elem())
		case interface{ Elem() gotypes.Type }: // pointers, slices, arrays and channels
			return in(t.Elem())
		case *gotypes.Signature:
			return in(t.Params()) || in(t.Results())
		case *gotypes.Tuple:
			return slices.ContainsFunc(slices.Collect(t.Variables()), func(v *gotypes.Var) bool { return in(v.Type()) })
		case *gotypes.Interface:
			return slices.ContainsFunc(slices.Collect(t.Methods()), func(m *gotypes.Func) bool { return in(m.Signature()) })
		}

		return false
	}

	return in(t)
}

// Linked returns the fields that share the name of field, itself first.
func (l *FieldLinks) Linked(field *gotypes.Var) []*gotypes.Var {
	root := l.find(field.Origin().Pos())

	var others []token.Pos

	for at := range l.parent {
		if at != field.Origin().Pos() && l.find(at) == root {
			others = append(others, at)
		}
	}

	slices.Sort(others)

	out := []*gotypes.Var{field.Origin()}
	for _, at := range others {
		out = append(out, l.fields[at])
	}

	return out
}

// StructOf returns a struct type that holds the field, or nil for one that the
// workspace writes no struct type of.
func (l *FieldLinks) StructOf(field *gotypes.Var) *gotypes.Struct {
	return l.structs[field.Origin().Pos()]
}

func (l *FieldLinks) find(at token.Pos) token.Pos {
	for {
		up, ok := l.parent[at]
		if !ok || up == at {
			return at
		}

		at = up
	}
}

func (l *FieldLinks) add(s *gotypes.Struct, f *gotypes.Var) token.Pos {
	at := f.Origin().Pos()
	if _, ok := l.parent[at]; !ok {
		l.parent[at], l.fields[at], l.structs[at] = at, f.Origin(), s
	}

	return l.find(at)
}

// pass records that a value of src passes to dst.
func (l *FieldLinks) pass(src, dst gotypes.Type) {
	if src == nil || dst == nil {
		return
	}

	src, dst = gotypes.Unalias(src), gotypes.Unalias(dst)
	if src == dst || l.seen[[2]gotypes.Type{src, dst}] {
		return
	}

	l.seen[[2]gotypes.Type{src, dst}] = true

	_, fromParam := src.(*gotypes.TypeParam)

	iface, ok := dst.Underlying().(*gotypes.Interface)
	if ok && !fromParam {
		l.implement(src, iface)
		return
	}

	a, isNamed := src.(*gotypes.Named)

	b, bothNamed := dst.(*gotypes.Named)
	if isNamed && bothNamed && a.Origin() == b.Origin() {
		for i := range min(a.TypeArgs().Len(), b.TypeArgs().Len()) {
			l.pass(a.TypeArgs().At(i), b.TypeArgs().At(i))
		}

		return
	}

	l.passUnderlying(src.Underlying(), dst.Underlying())
}

func (l *FieldLinks) passUnderlying(src, dst gotypes.Type) {
	switch src := src.(type) {
	case *gotypes.Struct:
		to, ok := dst.(*gotypes.Struct)
		if ok {
			l.passStruct(src, to)
		}
	case *gotypes.Pointer:
		to, ok := dst.(*gotypes.Pointer)
		if ok {
			l.pass(src.Elem(), to.Elem())
		}
	case *gotypes.Slice:
		to, ok := dst.(*gotypes.Slice)
		if ok {
			l.pass(src.Elem(), to.Elem())
		}
	case *gotypes.Array:
		to, ok := dst.(*gotypes.Array)
		if ok {
			l.pass(src.Elem(), to.Elem())
		}
	case *gotypes.Chan:
		to, ok := dst.(*gotypes.Chan)
		if ok {
			l.pass(src.Elem(), to.Elem())
		}
	case *gotypes.Map:
		to, ok := dst.(*gotypes.Map)
		if ok {
			l.pass(src.Key(), to.Key())
			l.pass(src.Elem(), to.Elem())
		}
	case *gotypes.Signature:
		to, ok := dst.(*gotypes.Signature)
		if ok {
			l.passTuple(src.Params(), to.Params())
			l.passTuple(src.Results(), to.Results())
		}
	}
}

func (l *FieldLinks) passTuple(src, dst *gotypes.Tuple) {
	for i := range min(src.Len(), dst.Len()) {
		l.pass(src.At(i).Type(), dst.At(i).Type())
	}
}

func (l *FieldLinks) passStruct(src, dst *gotypes.Struct) {
	// Instances of one declaration share their fields, and can hold ever larger ones.
	if src.NumFields() != dst.NumFields() || src.NumFields() > 0 && src.Field(0).Origin().Pos() == dst.Field(0).Origin().Pos() {
		return
	}

	for i := range src.NumFields() {
		a, b := src.Field(i), dst.Field(i)
		if a.Name() != b.Name() {
			return
		}

		// An embedded field is named by its type.
		if !a.Embedded() && !b.Embedded() {
			ra, rb := l.add(src, a), l.add(dst, b)
			l.parent[ra] = rb
		}

		l.pass(a.Type(), b.Type())
	}
}

// instantiate pairs a type argument with what its constraint lists, those of
// its own constraint when it is a type parameter.
func (l *FieldLinks) instantiate(arg, constraint gotypes.Type) {
	param, ok := arg.(*gotypes.TypeParam)
	if !ok {
		l.pass(arg, constraint)
		return
	}

	iface, ok := param.Constraint().Underlying().(*gotypes.Interface)
	if !ok {
		return
	}

	for e := range iface.EmbeddedTypes() {
		if union, ok := e.(*gotypes.Union); ok {
			for t := range union.Terms() {
				l.pass(t.Type(), constraint)
			}
		}
	}
}

// implement pairs what src needs to be what iface asks of it: the signatures of
// its methods, and the types a constraint lists.
func (l *FieldLinks) implement(src gotypes.Type, iface *gotypes.Interface) {
	l.boxed = append(l.boxed, src)

	for m := range iface.Methods() {
		obj, _, _ := gotypes.LookupFieldOrMethod(src, true, m.Pkg(), m.Name())

		f, ok := obj.(*gotypes.Func)
		if ok {
			l.pass(f.Type(), m.Type())
		}
	}

	for e := range iface.EmbeddedTypes() {
		switch e := e.(type) {
		case *gotypes.Union:
			for t := range e.Terms() {
				l.pass(src, t.Type())
			}
		default:
			if nested, ok := e.Underlying().(*gotypes.Interface); ok {
				l.implement(src, nested)
			} else {
				l.pass(src, e)
			}
		}
	}
}

// collect records what the conversion collector does not see.
func (l *FieldLinks) collect(info *gotypes.Info, file *ast.File) {
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.StructType:
			// Also those no value passes to have a struct type to look in.
			s, ok := info.TypeOf(n).(*gotypes.Struct)
			if ok {
				for f := range s.Fields() {
					l.add(s, f)
				}
			}
		case *ast.BinaryExpr:
			if n.Op == token.EQL || n.Op == token.NEQ {
				l.pass(info.TypeOf(n.X), info.TypeOf(n.Y))
			}
		case *ast.SwitchStmt:
			if n.Tag == nil {
				break
			}

			for _, clause := range n.Body.List {
				for _, e := range clause.(*ast.CaseClause).List {
					l.pass(info.TypeOf(e), info.TypeOf(n.Tag))
				}
			}
		case *ast.RangeStmt:
			if n.Tok == token.ASSIGN {
				l.ranged(info, n)
			}
		case *ast.CallExpr:
			l.copied(info, n)
		case *ast.IndexExpr:
			l.written(info, n.X, []ast.Expr{n.Index})
		case *ast.IndexListExpr:
			l.written(info, n.X, n.Indices)
		case *ast.TypeAssertExpr:
			if n.Type != nil {
				l.asserted = append(l.asserted, info.TypeOf(n.Type))
			}
		case *ast.TypeSwitchStmt:
			for _, clause := range n.Body.List {
				for _, e := range clause.(*ast.CaseClause).List {
					l.asserted = append(l.asserted, info.TypeOf(e))
				}
			}
		}

		return true
	})
}

// copied pairs the arguments of copy, whose recorded signature takes each as it is.
func (l *FieldLinks) copied(info *gotypes.Info, call *ast.CallExpr) {
	id, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if ok && info.Uses[id] == gotypes.Universe.Lookup("copy") && len(call.Args) == 2 {
		l.pass(info.TypeOf(call.Args[1]), info.TypeOf(call.Args[0]))
	}
}

// written pairs the type arguments an instance is written with and those it
// holds: identical instances are one, with the arguments of the first.
func (l *FieldLinks) written(info *gotypes.Info, generic ast.Expr, args []ast.Expr) {
	id, ok := ast.Unparen(generic).(*ast.Ident)
	if sel, selected := ast.Unparen(generic).(*ast.SelectorExpr); selected {
		id, ok = sel.Sel, true
	}

	if !ok {
		return
	}

	inst, ok := info.Instances[id]
	if !ok {
		return
	}

	for i := range min(len(args), inst.TypeArgs.Len()) {
		l.pass(info.TypeOf(args[i]), inst.TypeArgs.At(i))
	}

	named, ok := inst.Type.(*gotypes.Named)
	if !ok {
		return
	}

	for i := range min(len(args), named.TypeArgs().Len()) {
		l.pass(info.TypeOf(args[i]), named.TypeArgs().At(i))
	}
}

// ranged pairs what a range assigns to variables declared before it.
func (l *FieldLinks) ranged(info *gotypes.Info, n *ast.RangeStmt) {
	var key, value gotypes.Type

	t := underlying(info.TypeOf(n.X))

	ptr, ok := t.(*gotypes.Pointer)
	if ok {
		t = underlying(ptr.Elem())
	}

	switch t := t.(type) {
	case *gotypes.Slice:
		value = t.Elem()
	case *gotypes.Array:
		value = t.Elem()
	case *gotypes.Map:
		key, value = t.Key(), t.Elem()
	case *gotypes.Chan:
		key = t.Elem()
	case *gotypes.Signature:
		key, value = yielded(t)
	}

	if n.Key != nil {
		l.pass(key, info.TypeOf(n.Key))
	}

	if n.Value != nil {
		l.pass(value, info.TypeOf(n.Value))
	}
}

// yielded returns what a range over the iterator of type t yields.
func yielded(t *gotypes.Signature) (key, value gotypes.Type) {
	if t.Params().Len() != 1 {
		return nil, nil
	}

	yield, ok := underlying(t.Params().At(0).Type()).(*gotypes.Signature)
	if !ok {
		return nil, nil
	}

	if yield.Params().Len() > 0 {
		key = yield.Params().At(0).Type()
	}

	if yield.Params().Len() > 1 {
		value = yield.Params().At(1).Type()
	}

	return key, value
}
