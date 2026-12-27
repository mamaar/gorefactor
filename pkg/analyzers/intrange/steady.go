package intrange

import (
	"go/ast"
	"go/token"
	"go/types"
)

// steady reports whether the body of loop can change what bound reads only by
// assigning to it, which writes finds. A bound that calls a function or
// receives is never steady.
func steady(info *types.Info, decl ast.Decl, loop *ast.ForStmt, bound ast.Expr) bool {
	if info.Types[bound].Value != nil {
		return true
	}

	s := newStorage(info, decl, loop)
	fixed, shared := true, false

	ast.Inspect(bound, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.CallExpr:
			fixed = fixed && pure(info, e)

			if fixed && len(e.Args) == 1 {
				switch info.TypeOf(e.Args[0]).Underlying().(type) {
				case *types.Chan:
					fixed = false
				case *types.Map:
					shared = true
				}
			}
		case *ast.UnaryExpr:
			fixed = fixed && e.Op != token.ARROW
		case *ast.Ident:
			v, ok := info.Uses[e].(*types.Var)
			shared = shared || ok && !v.IsField() && !s.private(v)
		case *ast.SelectorExpr:
			sel := info.Selections[e]
			shared = shared || sel != nil && sel.Indirect()
		case *ast.StarExpr:
			shared = true
		case *ast.IndexExpr:
			_, array := info.TypeOf(e.X).Underlying().(*types.Array)
			shared = shared || !array
		}

		return true
	})

	return fixed && (!shared || s.inert(loop.Body))
}

// pure reports whether call is a conversion or a builtin that changes nothing.
func pure(info *types.Info, call *ast.CallExpr) bool {
	tv := info.Types[call.Fun]
	if tv.IsType() {
		return true
	}

	if !tv.IsBuiltin() {
		return false
	}

	switch types.ExprString(ast.Unparen(call.Fun)) {
	case "len", "cap", "min", "max", "real", "imag", "complex", "panic":
		return true
	}

	return false
}

// storage tells the variables that only an assignment in the function of a loop
// can change from those that other code may reach.
type storage struct {
	info    *types.Info
	decl    ast.Decl
	closure *ast.FuncLit // the innermost one around the loop, or nil
	escaped map[*types.Var]bool
}

func newStorage(info *types.Info, decl ast.Decl, loop *ast.ForStmt) *storage {
	s := &storage{info: info, decl: decl, escaped: make(map[*types.Var]bool)}

	escape := func(e ast.Expr) {
		if v := s.root(e); v != nil {
			s.escaped[v] = true
		}
	}

	ast.Inspect(decl, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.UnaryExpr:
			if e.Op == token.AND {
				escape(e.X)
			}
		case *ast.SliceExpr:
			escape(e.X)
		case *ast.SelectorExpr:
			// A method with a pointer receiver takes the address of its operand.
			sel := info.Selections[e]
			if sel != nil && sel.Kind() == types.MethodVal {
				_, pointer := sel.Obj().Type().(*types.Signature).Recv().Type().(*types.Pointer)
				if pointer {
					escape(e.X)
				}
			}
		case *ast.FuncLit:
			if e.Pos() <= loop.Pos() && loop.End() <= e.End() {
				s.closure = e
			}

			for _, target := range targets(e.Body) {
				v := s.root(target)
				if v != nil && (v.Pos() < e.Pos() || e.End() <= v.Pos()) {
					s.escaped[v] = true
				}
			}
		}

		return true
	})

	return s
}

// private reports whether v is a variable of the loop's function that nothing
// else can reach.
func (s *storage) private(v *types.Var) bool {
	var scope ast.Node = s.decl
	if s.closure != nil {
		scope = s.closure
	}

	return scope.Pos() <= v.Pos() && v.Pos() < scope.End() && !s.escaped[v]
}

// root returns the variable that holds what e names itself, or nil if e goes
// through a pointer, a slice or a map.
func (s *storage) root(e ast.Expr) *types.Var {
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		v, _ := s.info.ObjectOf(e).(*types.Var)
		return v
	case *ast.SelectorExpr:
		if sel := s.info.Selections[e]; sel != nil && !sel.Indirect() {
			return s.root(e.X)
		}
	case *ast.IndexExpr:
		if _, array := s.info.TypeOf(e.X).Underlying().(*types.Array); array {
			return s.root(e.X)
		}
	}

	return nil
}

// inert reports whether body calls nothing, does not communicate and writes
// only to private variables.
func (s *storage) inert(body *ast.BlockStmt) bool {
	for _, target := range targets(body) {
		if id, ok := target.(*ast.Ident); ok && id.Name == "_" {
			continue
		}

		if v := s.root(target); v == nil || !s.private(v) {
			return false
		}
	}

	inert := true

	ast.Inspect(body, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.CallExpr:
			inert = inert && pure(s.info, e)
		case *ast.UnaryExpr:
			inert = inert && e.Op != token.ARROW
		case *ast.SendStmt, *ast.SelectStmt:
			inert = false
		case *ast.RangeStmt:
			switch s.info.TypeOf(e.X).Underlying().(type) {
			case *types.Chan, *types.Signature:
				inert = false
			}
		}

		return inert
	})

	return inert
}

// targets returns what the statements in body assign to.
func targets(body *ast.BlockStmt) []ast.Expr {
	var found []ast.Expr

	ast.Inspect(body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			found = append(found, s.Lhs...)
		case *ast.IncDecStmt:
			found = append(found, s.X)
		case *ast.RangeStmt:
			if s.Key != nil {
				found = append(found, s.Key)
			}

			if s.Value != nil {
				found = append(found, s.Value)
			}
		}

		return true
	})

	return found
}
