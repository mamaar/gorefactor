package gocritic

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
)

// lengthIndex reports x[len(x)], and a slice bound that may be -1.
func (c checker) lengthIndex(index *ast.IndexExpr) {
	call, ok := index.Index.(*ast.CallExpr)
	if !ok || typeinfo.CalleeName(c.TypesInfo, call) != "len" || !c.same(call.Args[0], index.X) {
		return
	}

	switch c.TypesInfo.TypeOf(index.X).Underlying().(type) {
	case *types.Slice, *types.Array:
		c.report(index.Pos(), "offBy1", "index expr always panics; maybe you wanted %s[len(%s)-1]?",
			c.text(index.X), c.text(index.X))
	}
}

// indexOf returns the call if e is strings.Index or bytes.Index, else nil.
func (c checker) indexOf(e ast.Expr) *ast.CallExpr {
	call, ok := e.(*ast.CallExpr)
	if !ok || c.spreads(call) || !oneOf(typeinfo.CalleeName(c.TypesInfo, call), "strings.Index bytes.Index") {
		return nil
	}

	return call
}

// nestedIndex reports s[strings.Index(s, x):] and s[:strings.Index(s, x)].
func (c checker) nestedIndex(s *ast.SliceExpr) {
	bound := s.Low
	if bound == nil {
		bound = s.High
	} else if s.High != nil {
		return
	}

	if call := c.indexOf(bound); call != nil && c.same(call.Args[0], s.X) {
		c.report(s.Pos(), "offBy1", "Index() can return -1; maybe you wanted to do Index()+1")
	}
}

// indexAssigned returns i and the call if stmt is i := strings.Index(s, x).
func (c checker) indexAssigned(stmt ast.Stmt) (*ast.Ident, *ast.CallExpr) {
	a, ok := stmt.(*ast.AssignStmt)
	if !ok || a.Tok != token.DEFINE || len(a.Lhs) != 1 || len(a.Rhs) != 1 {
		return nil, nil
	}

	i, ok := a.Lhs[0].(*ast.Ident)

	call := c.indexOf(a.Rhs[0])
	if !ok || call == nil {
		return nil, nil
	}

	return i, call
}

// uncheckedIndex reports an index that the next statement slices with at once.
func (c checker) uncheckedIndex(list []ast.Stmt) {
	if len(list) < 2 {
		return
	}

	i, call := c.indexAssigned(list[0])
	next, ok := list[1].(*ast.AssignStmt)

	if call == nil || !ok || len(next.Rhs) != 1 {
		return
	}

	s, ok := next.Rhs[0].(*ast.SliceExpr)
	if !ok || !c.same(s.X, call.Args[0]) {
		return
	}

	x := c.text(s.X)

	switch {
	case s.Low == nil && s.High != nil && c.same(s.High, i):
		c.report(s.Pos(), "offBy1", "Index() can return -1; maybe you wanted to do %s[:%s+1]", x, i.Name)
	case s.High == nil && s.Low != nil && c.same(s.Low, i):
		c.report(s.Pos(), "offBy1", "Index() can return -1; maybe you wanted to do %s[%s+1:]", x, i.Name)
	}
}

// cut reports an index used only to split a string around a one-byte separator:
//
//	i := strings.Index(s, ":"); a, b = s[:i], s[i+1:]
//	if i := strings.Index(s, ":"); i >= 0 { a, b = s[:i], s[i+1:] }
func (c checker) cut(list []ast.Stmt) {
	if guarded, ok := list[0].(*ast.IfStmt); ok {
		cond, isBinary := guarded.Cond.(*ast.BinaryExpr)
		if guarded.Init == nil || !isBinary {
			return
		}

		i, call := c.indexAssigned(guarded.Init)
		found := call != nil && c.same(cond.X, i) &&
			(cond.Op == token.GEQ && c.isConstInt(cond.Y, "0") || cond.Op == token.NEQ && c.isConstInt(cond.Y, "-1"))

		if found {
			if a, b, ok := c.halves(guarded.Body.List, i, call); ok {
				c.report(guarded.Pos(), "wrapperFunc", "suggestion: if %s, %s, ok = strings.Cut(%s, %s); ok { ... }",
					a, b, c.text(call.Args[0]), c.text(call.Args[1]))
			}
		}

		return
	}

	i, call := c.indexAssigned(list[0])
	if call == nil {
		return
	}

	if a, b, ok := c.halves(list[1:], i, call); ok {
		c.report(list[0].Pos(), "wrapperFunc", "suggestion: %s, %s, _ = strings.Cut(%s, %s)",
			a, b, c.text(call.Args[0]), c.text(call.Args[1]))
	}
}

// halves returns a and b if list starts with a, b = s[:i], s[i+1:], or with
// the two assignments apart.
func (c checker) halves(list []ast.Stmt, i *ast.Ident, call *ast.CallExpr) (string, string, bool) {
	sep := c.TypesInfo.Types[call.Args[1]].Value
	if typeinfo.CalleeName(c.TypesInfo, call) != "strings.Index" || sep == nil || len(constant.StringVal(sep)) != 1 {
		return "", "", false
	}

	var lhs, rhs []ast.Expr

	used := 0

	for _, stmt := range list {
		a, ok := stmt.(*ast.AssignStmt)
		if !ok || a.Tok != token.ASSIGN || len(lhs) >= 2 {
			break
		}

		lhs, rhs = append(lhs, a.Lhs...), append(rhs, a.Rhs...)
		used++
	}

	s := c.text(call.Args[0])
	if len(lhs) != 2 || len(rhs) != 2 ||
		c.text(rhs[0]) != s+"[:"+i.Name+"]" || !c.from(rhs[1], call.Args[0], i) ||
		c.reads(list[used:], i) {
		return "", "", false
	}

	return c.text(lhs[0]), c.text(lhs[1]), true
}

// from reports whether e is x[i+1:].
func (c checker) from(e, x ast.Expr, i *ast.Ident) bool {
	s, ok := e.(*ast.SliceExpr)
	if !ok || s.High != nil || !c.same(s.X, x) {
		return false
	}

	sum, ok := s.Low.(*ast.BinaryExpr)

	return ok && sum.Op == token.ADD && c.same(sum.X, i) && c.isConstInt(sum.Y, "1")
}
