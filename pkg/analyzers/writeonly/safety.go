package writeonly

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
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

// makeReason accepts a size only when it is constant or a length, as make
// panics on a negative or huge one. A slice takes a length or capacity only
// as its single size or as the capacity over a length of 0, as len > cap
// panics, and only of an element small enough for len*size not to overflow.
func (s *scan) makeReason(call *ast.CallExpr) string {
	const panics = "makes a value of a size that may panic"

	sizes := call.Args[1:]
	dynamic := 0

	for _, size := range sizes {
		if s.info.Types[size].Value != nil {
			continue
		}

		c, _ := ast.Unparen(size).(*ast.CallExpr)
		if c == nil || !s.isBuiltin(c, "len") && !s.isBuiltin(c, "cap") {
			return panics
		}

		dynamic++
	}

	sl, ok := s.info.TypeOf(call).Underlying().(*types.Slice)
	if !ok || dynamic == 0 {
		return ""
	}

	if len(sizes) == 2 && !s.isZero(sizes[0]) {
		return panics
	}

	if !typeinfo.SizeKnown(sl.Elem()) || s.pass.TypesSizes.Sizeof(sl.Elem()) > 1<<16 {
		return panics
	}

	return ""
}

func (s *scan) isZero(e ast.Expr) bool {
	v := s.info.Types[e].Value

	return v != nil && constant.Sign(v) == 0
}

// appendReason accepts an append only onto a slice built by the expression or
// extended by its own statement, as append writes into spare capacity.
func (s *scan) appendReason(call *ast.CallExpr) string {
	if len(call.Args) == 0 || s.selfAppend[call] {
		return ""
	}

	if s.newSlice(call.Args[0]) {
		return ""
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
