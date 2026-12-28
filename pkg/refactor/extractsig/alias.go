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
// A call given &x, and a pointer method, are taken to keep the address, which
// matters only to a block that can change obj meanwhile.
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

		kept, handed, written := a.useOf(stack, obj)
		closure := a.capturedBy(stack, obj)
		held := kept || closure
		pointed = pointed || kept || handed && a.holdsDuringBlock(obj, id) && a.blockMayWrite(obj)
		captured = captured || closure
		within = within || held && id.Pos() >= a.blockStart && id.Pos() < a.blockEnd
		changes = changes || written

		return true
	})

	recovers := a.recovers()
	captured = captured || a.heldByLiteral(obj) || recovers && a.isResult(obj)

	// A closure sees nothing before something calls it, or recovers from a panic.
	return changes && (pointed || within || captured && (recovers || a.blockRunsCode()))
}

// holdsDuringBlock reports whether an address of obj that a call gets at id
// can be in use while the block runs, or be told from a copy afterwards.
func (a *analyzer) holdsDuringBlock(obj gotypes.Object, id *ast.Ident) bool {
	switch {
	case id.Pos() < a.blockStart || a.repeatRegion(obj) != nil || a.isResult(obj):
		return true
	case id.Pos() >= a.blockEnd:
		return false
	}

	found := false

	ast.Inspect(a.fn.Body, func(n ast.Node) bool {
		use, ok := n.(*ast.Ident)
		found = found || ok && a.info.Uses[use] == obj && (use.Pos() < a.blockStart || use.Pos() >= a.blockEnd)

		return !found
	})

	return found
}

// heldByLiteral reports whether a function literal around the block, which can
// be called again while the block runs, has obj from outside.
func (a *analyzer) heldByLiteral(obj gotypes.Object) bool {
	path := a.pathTo(a.stmts[0])

	for i, n := range path {
		lit, ok := n.(*ast.FuncLit)
		if ok && obj.Pos() < lit.Pos() && !calledOnSpot(path[:i+1]) {
			return true
		}
	}

	return false
}

// recovers reports whether the function can go on after a panic.
func (a *analyzer) recovers() bool {
	found := false

	ast.Inspect(a.fn.Body, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		found = found || ok && a.info.Uses[id] == gotypes.Universe.Lookup("recover")

		return !found
	})

	return found
}

// isResult reports whether obj is a named result of the block's function.
func (a *analyzer) isResult(obj gotypes.Object) bool {
	for v := range a.innerSig.Results().Variables() {
		if v == obj {
			return true
		}
	}

	return false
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

// blockMayWrite reports whether obj can get another value while the block
// runs: it runs code, or writes obj or what a reference leads to.
func (a *analyzer) blockMayWrite(obj gotypes.Object) bool {
	if a.blockRunsCode() {
		return true
	}

	found := false
	note := func(written ast.Expr) {
		base := baseIdent(written)
		found = found || base == nil || a.objectOf(base) == obj || a.mutationVisibleToCaller(written)
	}

	for _, s := range a.stmts {
		ast.Inspect(s, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for _, l := range n.Lhs {
					note(l)
				}
			case *ast.IncDecStmt:
				note(n.X)
			case *ast.RangeStmt:
				if n.Tok == token.ASSIGN {
					note(n.Key)

					if n.Value != nil {
						note(n.Value)
					}
				}
			case *ast.CallExpr:
				id, ok := ast.Unparen(n.Fun).(*ast.Ident)
				if ok {
					// These write into what they are given.
					switch a.info.Uses[id] {
					case gotypes.Universe.Lookup("append"), gotypes.Universe.Lookup("clear"), gotypes.Universe.Lookup("copy"):
						found = true
					}
				}
			}

			return !found
		})
	}

	return found
}

// useOf reports whether the identifier at the top of stack keeps the address of
// its variable, or hands it to a call that runs on the spot, and whether it may
// give the variable another value.
func (a *analyzer) useOf(stack []ast.Node, obj gotypes.Object) (kept, handed, written bool) {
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
		return false, false, false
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
			handed = a.argument(stack[:i+1])
			return !handed, handed, true
		}
	case *ast.SliceExpr:
		_, array := a.info.TypeOf(expr).Underlying().(*gotypes.Array)
		if array && p.X == expr {
			handed = a.argument(stack[:i+1])
			return !handed, handed, true
		}
	case *ast.SelectorExpr:
		if p.X == expr && a.takesReceiverAddress(p) {
			call, called := stack[i-1].(*ast.CallExpr)
			if !called || call.Fun != p {
				return true, false, true
			}

			switch stack[i-2].(type) {
			case *ast.GoStmt, *ast.DeferStmt:
				return true, false, true
			}

			return false, true, true
		}
	}

	return false, false, written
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
// a call that runs where it stands and can keep it.
func (a *analyzer) argument(stack []ast.Node) bool {
	expr := stack[len(stack)-1]
	call, ok := stack[len(stack)-2].(*ast.CallExpr)

	if !ok || !slices.Contains(call.Args, expr.(ast.Expr)) {
		return false
	}

	fun, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if ok && a.info.Uses[fun] == gotypes.Universe.Lookup("copy") {
		return false
	}

	switch stack[len(stack)-3].(type) {
	case *ast.GoStmt, *ast.DeferStmt:
		return false
	}

	return true
}

// calledOnSpot reports whether the function literal at the top of stack is
// called where it stands, by nothing but that call.
func calledOnSpot(stack []ast.Node) bool {
	call, ok := stack[len(stack)-2].(*ast.CallExpr)
	if !ok || call.Fun != stack[len(stack)-1] {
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

		if !calledOnSpot(stack[:i+1]) {
			return true
		}
	}

	return false
}
