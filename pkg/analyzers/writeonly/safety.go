package writeonly

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
)

// exprReason returns why evaluating exprs could be observed, or "" when
// dropping them changes nothing: no call but make, len, cap, append and
// conversions, no receive, and nothing that can panic.
func (s *scan) exprReason(exprs ...ast.Expr) string {
	for _, e := range exprs {
		if r := s.walkReason(e); r != "" {
			return r
		}
	}

	return ""
}

func (s *scan) walkReason(root ast.Expr) string {
	reason := ""

	ast.Inspect(root, func(n ast.Node) bool {
		e, ok := n.(ast.Expr)
		if !ok || reason != "" {
			return reason == ""
		}

		if tv, has := s.info.Types[e]; has && (tv.IsType() || tv.Value != nil) {
			return false
		}

		switch e := e.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			reason = s.callReason(e)
		case *ast.UnaryExpr:
			if e.Op == token.ARROW {
				reason = "receives from a channel"
			}
		case *ast.StarExpr:
			reason = "dereferences a pointer, which can panic"
		case *ast.TypeAssertExpr:
			reason = "asserts a type, which can panic"
		case *ast.SliceExpr:
			reason = "slices a value, which can panic"
		case *ast.IndexExpr, *ast.IndexListExpr:
			reason = s.indexReason(e)
		case *ast.SelectorExpr:
			reason = s.selectorReason(e)
		case *ast.BinaryExpr:
			reason = s.binaryReason(e)
		case *ast.CompositeLit:
			reason = s.literalReason(e)
		}

		return reason == ""
	})

	return reason
}

func (s *scan) callReason(call *ast.CallExpr) string {
	if s.info.Types[call.Fun].IsType() {
		return s.conversionReason(call)
	}

	id, _ := ast.Unparen(call.Fun).(*ast.Ident)
	if id == nil {
		return "calls a function"
	}

	b, ok := s.info.Uses[id].(*types.Builtin)
	if !ok {
		return "calls " + id.Name
	}

	switch b.Name() {
	case "len", "cap":
		return ""
	case "make":
		return s.makeReason(call)
	case "append":
		return s.appendReason(call)
	}

	return "calls " + b.Name()
}

// makeReason accepts a size only when it is constant, as make panics on a negative or huge one.
func (s *scan) makeReason(call *ast.CallExpr) string {
	for _, size := range call.Args[1:] {
		if s.info.Types[size].Value == nil {
			return "makes a value of a size that may panic"
		}
	}

	return ""
}

// appendReason accepts an append only onto a slice nothing else shares, as append writes into spare capacity.
func (s *scan) appendReason(call *ast.CallExpr) string {
	if len(call.Args) == 0 {
		return ""
	}

	switch first := ast.Unparen(call.Args[0]).(type) {
	case *ast.CompositeLit:
		return ""
	case *ast.CallExpr:
		if s.isBuiltin(first, "make") {
			return ""
		}
	case *ast.Ident:
		if v, ok := s.info.Uses[first].(*types.Var); ok && s.fresh(v) {
			return ""
		}
	}

	return "appends to a slice that may share its array with another"
}

func (s *scan) conversionReason(call *ast.CallExpr) string {
	if len(call.Args) != 1 {
		return ""
	}

	to, from := s.info.TypeOf(call), s.info.TypeOf(call.Args[0])
	if to == nil || from == nil {
		return "converts a value of unknown type"
	}

	if isTypeParam(to) || isTypeParam(from) {
		return "converts a value of a type parameter"
	}

	_, fromSlice := from.Underlying().(*types.Slice)
	if !fromSlice {
		return ""
	}

	switch u := to.Underlying().(type) {
	case *types.Array:
		return "converts a slice to an array, which can panic"
	case *types.Pointer:
		if _, ok := u.Elem().Underlying().(*types.Array); ok {
			return "converts a slice to an array, which can panic"
		}
	}

	return ""
}

func (s *scan) indexReason(e ast.Expr) string {
	ix, ok := e.(*ast.IndexExpr)
	if !ok {
		return "" // instantiation of a generic function
	}

	t := s.info.TypeOf(ix.X)
	if t == nil {
		return "indexes a value of unknown type"
	}

	switch u := t.Underlying().(type) {
	case *types.Signature:
		return ""
	case *types.Map:
		if !hashSafe(u.Key()) {
			return "indexes a map of interface keys, which can panic"
		}

		return ""
	}

	return "indexes a slice, array or string, which can panic"
}

func (s *scan) selectorReason(sel *ast.SelectorExpr) string {
	se := s.info.Selections[sel]
	if se == nil {
		return ""
	}

	if se.Indirect() {
		return "dereferences a pointer, which can panic"
	}

	if fn, ok := se.Obj().(*types.Func); ok && se.Kind() == types.MethodVal {
		if recv := fn.Signature().Recv(); recv != nil && types.IsInterface(recv.Type()) {
			return "takes a method value of an interface, which can panic"
		}
	}

	return ""
}

func (s *scan) binaryReason(b *ast.BinaryExpr) string {
	switch b.Op {
	case token.QUO, token.REM:
		return s.divisionReason(s.info.TypeOf(b), b.Y)
	case token.SHL, token.SHR:
		return s.shiftReason(b.Y)
	case token.EQL, token.NEQ:
		x, y := s.info.TypeOf(b.X), s.info.TypeOf(b.Y)
		if x == nil || y == nil || !hashSafe(x) && !hashSafe(y) {
			return "compares interface values, which can panic"
		}
	}

	return ""
}

func (s *scan) divisionReason(operand types.Type, divisor ast.Expr) string {
	if s.info.Types[divisor].Value != nil || isFloat(operand) {
		return ""
	}

	return "divides by a value that may be zero"
}

func (s *scan) shiftReason(count ast.Expr) string {
	if s.info.Types[count].Value != nil {
		return ""
	}

	if t := s.info.TypeOf(count); t != nil {
		if b, ok := t.Underlying().(*types.Basic); ok && b.Info()&types.IsUnsigned != 0 {
			return ""
		}
	}

	return "shifts by a value that may be negative"
}

// opReason returns why dropping `lhs op= rhs` could change behaviour beyond the write.
func (s *scan) opReason(tok token.Token, lhs, rhs ast.Expr) string {
	switch tok {
	case token.QUO_ASSIGN, token.REM_ASSIGN:
		return s.divisionReason(s.info.TypeOf(lhs), rhs)
	case token.SHL_ASSIGN, token.SHR_ASSIGN:
		return s.shiftReason(rhs)
	}

	return ""
}

func (s *scan) literalReason(lit *ast.CompositeLit) string {
	t := s.info.TypeOf(lit)
	if t == nil {
		return "builds a value of unknown type"
	}

	if m, ok := t.Underlying().(*types.Map); ok && !hashSafe(m.Key()) {
		return "builds a map of interface keys, which can panic"
	}

	return ""
}

func (s *scan) isBuiltin(call *ast.CallExpr, name string) bool {
	id, _ := ast.Unparen(call.Fun).(*ast.Ident)
	if id == nil {
		return false
	}

	b, ok := s.info.Uses[id].(*types.Builtin)

	return ok && b.Name() == name
}

// hashSafe reports whether comparing or hashing values of t cannot panic.
func hashSafe(t types.Type) bool {
	switch u := t.Underlying().(type) {
	case *types.Basic, *types.Pointer, *types.Chan, *types.Map, *types.Slice, *types.Signature:
		return true
	case *types.Struct:
		for f := range u.Fields() {
			if !hashSafe(f.Type()) {
				return false
			}
		}

		return true
	case *types.Array:
		return hashSafe(u.Elem())
	}

	return false
}

func isFloat(t types.Type) bool {
	if t == nil {
		return false
	}

	b, ok := t.Underlying().(*types.Basic)

	return ok && b.Info()&(types.IsFloat|types.IsComplex) != 0
}

func isTypeParam(t types.Type) bool {
	_, ok := types.Unalias(t).(*types.TypeParam)

	return ok
}

// storeReason returns why dropping the store of exprs could be observed: a
// value other code can reach and that holds pointers stays alive while a
// variable holds it, which a finalizer, cleanup or weak pointer can see.
func (s *scan) storeReason(exprs ...ast.Expr) string {
	for _, e := range exprs {
		if s.shared(e) {
			return "stores a value other code may hold, which keeps it alive"
		}
	}

	return ""
}

// shared reports whether e may denote a value with pointers that exists
// before it is evaluated. Only values built by the statement itself do not.
func (s *scan) shared(e ast.Expr) bool {
	e = ast.Unparen(e)

	t := s.info.TypeOf(e)
	if t == nil {
		return true
	}

	if tv := s.info.Types[e]; tv.Value != nil || !hasPointers(t) {
		return false
	}

	switch e := e.(type) {
	case *ast.Ident:
		_, isNil := s.info.Uses[e].(*types.Nil)

		return !isNil
	case *ast.CompositeLit:
		return s.sharedElements(e, t)
	case *ast.UnaryExpr:
		lit, ok := ast.Unparen(e.X).(*ast.CompositeLit)

		return e.Op != token.AND || !ok || s.shared(lit)
	case *ast.FuncLit:
		return s.capturesPointers(e)
	case *ast.CallExpr:
		return s.sharedCall(e)
	}

	return true
}

func (s *scan) sharedElements(lit *ast.CompositeLit, t types.Type) bool {
	_, isStruct := t.Underlying().(*types.Struct)

	for _, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if !isStruct && s.shared(kv.Key) {
				return true
			}

			el = kv.Value
		}

		if s.shared(el) {
			return true
		}
	}

	return false
}

func (s *scan) sharedCall(call *ast.CallExpr) bool {
	if s.info.Types[call.Fun].IsType() {
		return len(call.Args) != 1 || s.shared(call.Args[0])
	}

	switch {
	case s.isBuiltin(call, "make"):
		return false
	case s.isBuiltin(call, "append") && len(call.Args) > 0:
		if first, ok := ast.Unparen(call.Args[0]).(*ast.Ident); !ok || !s.freshSlice(first) {
			if s.shared(call.Args[0]) {
				return true
			}
		}

		return slices.ContainsFunc(call.Args[1:], s.shared)
	}

	return true
}

func (s *scan) freshSlice(id *ast.Ident) bool {
	v, _ := s.info.Uses[id].(*types.Var)

	return v != nil && s.fresh(v)
}

// capturesPointers reports whether lit uses a local variable of its
// surroundings that holds pointers.
func (s *scan) capturesPointers(lit *ast.FuncLit) bool {
	found := false

	ast.Inspect(lit, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return !found
		}

		v, _ := s.info.Uses[id].(*types.Var)
		if v != nil && !v.IsField() && v.Parent() != s.pass.Pkg.Scope() && (v.Pos() < lit.Pos() || v.Pos() >= lit.End()) && hasPointers(v.Type()) {
			found = true
		}

		return !found
	})

	return found
}

func hasPointers(t types.Type) bool {
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return u.Kind() == types.UnsafePointer
	case *types.Struct:
		for f := range u.Fields() {
			if hasPointers(f.Type()) {
				return true
			}
		}

		return false
	case *types.Array:
		return hasPointers(u.Elem())
	}

	return true
}
