package navigation

import (
	"go/ast"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"
)

// expectation is what the code around the marker asks of what is written there.
type expectation struct {
	want   gotypes.Type // of the value, or nil
	name   string       // what the value goes into is called
	called bool         // parentheses follow
	args   int          // in them, -1 when not known
	// statement says that the name starts a statement, assigned that it is
	// what a value goes into.
	statement, assigned bool
	// selected says that a dot follows.
	selected bool
	// ranged and measured: it is ranged over, or its length asked.
	ranged, measured bool
}

// expect says what is asked of the expression that ends the stack.
func (c *checked) expect(stack []ast.Node) expectation {
	e := expectation{args: -1}

	for i := len(stack) - 1; i > 0; i-- {
		n, parent := stack[i], stack[i-1]

		switch p := parent.(type) {
		case *ast.SelectorExpr:
			if p.Sel == n {
				continue
			}

			e.selected = true
		case *ast.ParenExpr:
			continue
		case *ast.StarExpr:
			return e
		case *ast.UnaryExpr:
			switch p.Op {
			case token.NOT:
				e.want = gotypes.Typ[gotypes.Bool]
			case token.AND:
				continue
			}
		case *ast.CallExpr:
			if p.Fun == n {
				e.called = true
				if p.Rparen.IsValid() {
					e.args = c.arguments(p)
				}

				continue
			}

			c.argument(p, n, &e)
		case *ast.ExprStmt:
			e.statement = !e.called
		case *ast.AssignStmt:
			c.assignment(p, n, &e)
		case *ast.ValueSpec:
			if p.Type != nil {
				e.want = c.typeOf(p.Type)
			}

			for j, v := range p.Values {
				if v == n && j < len(p.Names) {
					e.name = p.Names[j].Name
				}
			}
		case *ast.ReturnStmt:
			c.returned(stack[:i], p, n, &e)
		case *ast.BinaryExpr:
			c.operand(stack[:i], p, n, &e)
		case *ast.KeyValueExpr:
			if p.Value == n && i > 1 {
				c.element(stack[i-2], p, &e)
			}
		case *ast.CompositeLit:
			c.element(p, n, &e)
		case *ast.IfStmt:
			if p.Cond == n {
				e.want = gotypes.Typ[gotypes.Bool]
			}
		case *ast.ForStmt:
			if p.Cond == n {
				e.want = gotypes.Typ[gotypes.Bool]
			}
		case *ast.CaseClause:
			// Of the switch around the block around the clause.
			if i > 2 {
				sw, ok := stack[i-3].(*ast.SwitchStmt)
				if ok && sw.Tag != nil {
					e.want = c.typeOf(sw.Tag)
				} else if ok {
					e.want = gotypes.Typ[gotypes.Bool]
				}
			}
		case *ast.SendStmt:
			if p.Value == n {
				ch, ok := underlying(c.typeOf(p.Chan)).(*gotypes.Chan)
				if ok {
					e.want = ch.Elem()
				}
			}
		case *ast.IndexExpr:
			if p.Index == n {
				m, ok := underlying(c.typeOf(p.X)).(*gotypes.Map)
				if ok {
					e.want = m.Key()
				} else {
					e.want = gotypes.Typ[gotypes.Int]
				}
			}
		case *ast.RangeStmt:
			e.ranged = p.X == n
		}

		break
	}

	e.want = useful(e.want)

	return e
}

// useful returns t unless it says nothing about what fits.
func useful(t gotypes.Type) gotypes.Type {
	if t == nil {
		return nil
	}

	switch u := t.Underlying().(type) {
	case *gotypes.Basic:
		if u.Kind() == gotypes.Invalid || u.Kind() == gotypes.UntypedNil {
			return nil
		}
	case *gotypes.Interface:
		_, generic := t.(*gotypes.TypeParam)
		if u.Empty() || generic {
			return nil
		}
	}

	return t
}

func underlying(t gotypes.Type) gotypes.Type {
	if t == nil {
		return nil
	}

	return t.Underlying()
}

func (c *checked) typeOf(x ast.Expr) gotypes.Type {
	tv, ok := c.info.Types[x]
	if ok {
		return tv.Type
	}

	id, ok := x.(*ast.Ident)
	if ok {
		obj := c.info.ObjectOf(id)
		if obj != nil {
			return obj.Type()
		}
	}

	return nil
}

// arguments counts what a call is given, -1 when it is one not yet written.
func (c *checked) arguments(call *ast.CallExpr) int {
	if len(call.Args) == 1 {
		id, ok := call.Args[0].(*ast.Ident)
		if ok && id.Name == marker {
			return -1
		}
	}

	return len(call.Args)
}

// argument fills in e for n, an argument of call.
func (c *checked) argument(call *ast.CallExpr, n ast.Node, e *expectation) {
	at := -1

	for j, a := range call.Args {
		if a == n {
			at = j
		}
	}

	if at < 0 {
		return
	}

	fun := ast.Unparen(call.Fun)

	id, ok := fun.(*ast.Ident)
	if ok {
		builtin, ok := c.info.Uses[id].(*gotypes.Builtin)
		if ok {
			switch builtin.Name() {
			case "len", "cap":
				e.measured = true
			case "append":
				if at == 0 {
					return
				}

				slice, ok := underlying(c.typeOf(call.Args[0])).(*gotypes.Slice)
				if ok && call.Ellipsis.IsValid() {
					e.want = c.typeOf(call.Args[0])
				} else if ok {
					e.want = slice.Elem()
				}
			}

			return
		}
	}

	tv := c.info.Types[call.Fun]
	if tv.IsType() {
		e.want = tv.Type
		return
	}

	sig, ok := underlying(c.typeOf(call.Fun)).(*gotypes.Signature)
	if !ok {
		return
	}

	params := sig.Params()

	switch {
	case sig.Variadic() && at >= params.Len()-1:
		last := params.At(params.Len() - 1)
		e.name = last.Name()

		slice, ok := last.Type().Underlying().(*gotypes.Slice)
		if ok && !call.Ellipsis.IsValid() {
			e.want = slice.Elem()
		} else {
			e.want = last.Type()
		}
	case at < params.Len():
		e.name, e.want = params.At(at).Name(), params.At(at).Type()
	}
}

func (c *checked) assignment(s *ast.AssignStmt, n ast.Node, e *expectation) {
	for j, l := range s.Lhs {
		if l != n {
			continue
		}

		// A name alone is a statement being started.
		id, alone := l.(*ast.Ident)
		if alone && id.Name == marker && s.Tok == token.DEFINE {
			return
		}

		e.assigned = true

		if len(s.Rhs) == len(s.Lhs) && s.Tok != token.DEFINE {
			e.want = c.typeOf(s.Rhs[j])
		}

		return
	}

	for j, r := range s.Rhs {
		if r != n || len(s.Lhs) != len(s.Rhs) {
			continue
		}

		e.name = nameOf(s.Lhs[j])

		if s.Tok != token.DEFINE {
			e.want = c.typeOf(s.Lhs[j])
		}
	}
}

// nameOf returns the last name of x.
func nameOf(x ast.Expr) string {
	switch x := x.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	}

	return ""
}

func (c *checked) returned(outer []ast.Node, s *ast.ReturnStmt, n ast.Node, e *expectation) {
	sig := c.signatureAround(outer)
	if sig == nil {
		return
	}

	for j, r := range s.Results {
		if r == n && j < sig.Results().Len() {
			e.want = sig.Results().At(j).Type()
			e.name = sig.Results().At(j).Name()
		}
	}
}

// signatureAround returns that of the innermost function of stack.
func (c *checked) signatureAround(stack []ast.Node) *gotypes.Signature {
	for _, s := range slices.Backward(stack) {
		switch f := s.(type) {
		case *ast.FuncLit:
			sig, _ := c.typeOf(f).(*gotypes.Signature)
			return sig
		case *ast.FuncDecl:
			fn, ok := c.info.Defs[f.Name].(*gotypes.Func)
			if !ok {
				return nil
			}

			return fn.Signature()
		}
	}

	return nil
}

// operand fills in e for n, an operand of b.
func (c *checked) operand(outer []ast.Node, b *ast.BinaryExpr, n ast.Node, e *expectation) {
	switch b.Op {
	case token.LAND, token.LOR:
		e.want = gotypes.Typ[gotypes.Bool]
		return
	case token.SHL, token.SHR:
		e.want = gotypes.Typ[gotypes.Int]
		return
	}

	other := b.X
	if other == n {
		other = b.Y
	}

	t := c.typeOf(other)
	if b, ok := t.(*gotypes.Basic); ok && b.Kind() == gotypes.UntypedNil {
		return
	}

	e.want = t

	id, ok := other.(*ast.Ident)
	if ok && id.Name != "nil" || !ok {
		e.name = strings.TrimSuffix(nameOf(other), "()")
	}

	// The result of arithmetic is what the operator's is.
	if useful(e.want) == nil && b.Op != token.EQL && b.Op != token.NEQ {
		e.want = c.expect(outer).want
	}
}

// element fills in e for n, an element or the value of one of a literal.
func (c *checked) element(lit ast.Node, n ast.Node, e *expectation) {
	composite, ok := lit.(*ast.CompositeLit)
	if !ok {
		return
	}

	t := c.typeOf(composite)
	if t == nil {
		return
	}

	p, ok := t.Underlying().(*gotypes.Pointer)
	if ok {
		t = p.Elem()
	}

	kv, keyed := n.(*ast.KeyValueExpr)

	switch u := t.Underlying().(type) {
	case *gotypes.Slice:
		e.want = u.Elem()
	case *gotypes.Array:
		e.want = u.Elem()
	case *gotypes.Map:
		if keyed {
			e.want = u.Elem()
		} else {
			e.want = u.Key()
		}
	case *gotypes.Struct:
		if !keyed {
			return
		}

		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			return
		}

		for field := range u.Fields() {
			if field.Name() == key.Name {
				e.want, e.name = field.Type(), field.Name()
			}
		}
	}
}
