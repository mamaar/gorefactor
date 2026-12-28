package extractsig

import (
	"go/ast"
	"go/token"
	gotypes "go/types"
	"slices"
)

// aliased reports whether something that holds on to the variable obj could
// tell a copy of it from obj itself: obj is captured by a closure or has its
// address kept, and may get another value.
//
// Ceiling: a function given &x as an argument is taken not to keep it.
func (a *analyzer) aliased(obj gotypes.Object) bool {
	var pointed, captured, changes, within bool

	var stack []ast.Node

	ast.Inspect(a.fn, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}

		stack = append(stack, n)

		id, ok := n.(*ast.Ident)
		if !ok || a.info.Uses[id] != obj && a.info.Defs[id] != obj {
			return true
		}

		kept, written := a.useOf(stack, obj)
		closure := a.capturedBy(stack, obj)
		held := kept || closure
		pointed = pointed || kept
		captured = captured || closure
		within = within || held && id.Pos() >= a.blockStart && id.Pos() < a.blockEnd
		changes = changes || written

		return true
	})

	// A closure sees nothing before something calls it.
	return changes && (pointed || within || captured && a.blockRunsCode())
}

// blockRunsCode reports whether the block calls a function, or sends or
// receives, after which other code may have run.
func (a *analyzer) blockRunsCode() bool {
	found := false

	for _, s := range a.stmts {
		ast.Inspect(s, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				tv := a.info.Types[n.Fun]
				found = found || !tv.IsType() && !tv.IsBuiltin()
			case *ast.SendStmt, *ast.GoStmt, *ast.SelectStmt:
				found = true
			case *ast.UnaryExpr:
				found = found || n.Op == token.ARROW
			}

			return !found
		})
	}

	return found
}

// useOf reports whether the identifier at the top of stack keeps the address of
// its variable, and whether it may give the variable another value.
func (a *analyzer) useOf(stack []ast.Node, obj gotypes.Object) (kept, written bool) {
	id := stack[len(stack)-1].(*ast.Ident)
	expr := ast.Expr(id)
	i := len(stack) - 2

	// Out to the whole of what is a part of the variable itself.
	for ; i >= 0; i-- {
		part, ok := stack[i].(ast.Expr)
		if !ok || !a.partOf(part, expr) {
			break
		}

		expr = part
	}

	if i < 0 {
		return false, false
	}

	switch p := stack[i].(type) {
	case *ast.AssignStmt:
		// The := that declares it gives it its first value.
		written = slices.Contains(p.Lhs, expr) && (a.info.Defs[id] != obj)
	case *ast.IncDecStmt:
		written = true
	case *ast.RangeStmt:
		written = p.Tok == token.ASSIGN && (p.Key == expr || p.Value == expr)
	case *ast.UnaryExpr:
		if p.Op == token.AND {
			return !argument(stack[:i+1]), true
		}
	case *ast.SliceExpr:
		_, array := a.info.TypeOf(expr).Underlying().(*gotypes.Array)
		if array && p.X == expr {
			return !argument(stack[:i+1]), true
		}
	case *ast.SelectorExpr:
		if p.X == expr && a.takesReceiverAddress(p) {
			call, called := stack[i-1].(*ast.CallExpr)
			if !called || call.Fun != p {
				return true, true
			}

			switch stack[i-2].(type) {
			case *ast.GoStmt, *ast.DeferStmt:
				return true, true
			}

			return false, true
		}
	}

	return false, written
}

// partOf reports whether outer is inner, or a field or element stored in it.
func (a *analyzer) partOf(outer, inner ast.Expr) bool {
	switch e := outer.(type) {
	case *ast.ParenExpr:
		return e.X == inner
	case *ast.SelectorExpr:
		t := a.info.TypeOf(e.X)
		field, ok := a.info.Uses[e.Sel].(*gotypes.Var)

		return e.X == inner && ok && field.IsField() && t != nil && !isPointer(t)
	case *ast.IndexExpr:
		if e.X != inner {
			return false
		}

		_, array := a.info.TypeOf(e.X).Underlying().(*gotypes.Array)

		return array
	}

	return false
}

func isPointer(t gotypes.Type) bool {
	_, ok := t.Underlying().(*gotypes.Pointer)
	return ok
}

// takesReceiverAddress reports whether sel names a pointer method of a value
// that is no pointer.
func (a *analyzer) takesReceiverAddress(sel *ast.SelectorExpr) bool {
	fn, ok := a.info.Uses[sel.Sel].(*gotypes.Func)
	if !ok || fn.Signature().Recv() == nil {
		return false
	}

	t := a.info.TypeOf(sel.X)

	return t != nil && !isPointer(t) && isPointer(fn.Signature().Recv().Type())
}

// argument reports whether the expression at the top of stack is an argument of
// a call that runs where it stands.
func argument(stack []ast.Node) bool {
	expr := stack[len(stack)-1]
	call, ok := stack[len(stack)-2].(*ast.CallExpr)

	if !ok || !slices.Contains(call.Args, expr.(ast.Expr)) {
		return false
	}

	switch stack[len(stack)-3].(type) {
	case *ast.GoStmt, *ast.DeferStmt:
		return false
	}

	return true
}

// capturedBy reports whether a function literal of stack may use obj after the
// code around it has gone on: one that is declared inside obj's scope, does not
// hold the whole block, and is not called on the spot.
func (a *analyzer) capturedBy(stack []ast.Node, obj gotypes.Object) bool {
	for i, n := range stack {
		lit, ok := n.(*ast.FuncLit)
		if !ok || lit.Pos() <= obj.Pos() && obj.Pos() < lit.End() ||
			lit.Body.Pos() <= a.blockStart && a.blockEnd <= lit.Body.End() {
			continue
		}

		call, called := stack[i-1].(*ast.CallExpr)
		if called && call.Fun == lit {
			switch stack[i-2].(type) {
			case *ast.GoStmt, *ast.DeferStmt:
			default:
				continue
			}
		}

		return true
	}

	return false
}
