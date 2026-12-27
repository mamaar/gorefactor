package gocritic

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strconv"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
)

func (c checker) binary(b *ast.BinaryExpr) {
	c.duplicateOperands(b)
	c.condition(b)
	c.lengthComparison(b)
	c.containsSuggestion(b)
}

func (c checker) duplicateOperands(b *ast.BinaryExpr) {
	switch b.Op {
	case token.EQL, token.NEQ, token.SUB, token.QUO:
		// x != x finds NaN.
		if c.isFloat(b.X) {
			return
		}
	case token.OR, token.AND, token.XOR, token.AND_NOT, token.REM,
		token.LSS, token.GTR, token.LEQ, token.GEQ, token.LAND, token.LOR:
	default:
		return
	}

	if c.pure(b.X) && c.same(b.X, b.Y) {
		c.report(b.Pos(), "dupSubExpr", "suspicious identical LHS and RHS for `%s` operator", b.Op)
	}
}

func (c checker) isFloat(e ast.Expr) bool {
	basic, ok := c.TypesInfo.TypeOf(e).Underlying().(*types.Basic)

	return ok && basic.Info()&types.IsFloat != 0
}

// condition reports x < a && x > b for constants a < b, and x == a && x == b.
func (c checker) condition(b *ast.BinaryExpr) {
	l, lok := b.X.(*ast.BinaryExpr)
	r, rok := b.Y.(*ast.BinaryExpr)

	if b.Op != token.LAND || !lok || !rok || !c.same(l.X, r.X) {
		return
	}

	if l.Op == token.EQL && r.Op == token.EQL && c.pure(r.Y) {
		c.report(b.Pos(), "badCond", "`%s` condition is suspicious", c.text(b))
		return
	}

	low, high := c.TypesInfo.Types[l.Y].Value, c.TypesInfo.Types[r.Y].Value
	below := l.Op == token.LSS || l.Op == token.LEQ
	above := r.Op == token.GTR || r.Op == token.GEQ

	if below && above && low != nil && high != nil && constant.Compare(low, token.LSS, high) {
		c.report(b.Pos(), "badCond", "`%s` condition is always false", c.text(b))
	}
}

// lengthComparison reports comparisons that the sign of a length settles.
func (c checker) lengthComparison(b *ast.BinaryExpr) {
	call, ok := b.X.(*ast.CallExpr)
	if !ok || c.callee(call) != "len" || !c.isConstInt(b.Y, "0") {
		return
	}

	switch b.Op {
	case token.GEQ:
		c.report(b.Pos(), "sloppyLen", "%s is always true", c.text(b))
	case token.LSS:
		c.report(b.Pos(), "sloppyLen", "%s is always false", c.text(b))
	case token.LEQ:
		c.report(b.Pos(), "sloppyLen", "%s can be %s == 0", c.text(b), c.text(call))
	}
}

func (c checker) star(star *ast.StarExpr) {
	call, ok := ast.Unparen(star.X).(*ast.CallExpr)
	if !ok {
		return
	}

	switch name := c.callee(call); {
	case name == "new":
		c.newDeref(star, call)
	case strings.HasPrefix(name, "flag.") && oneOf(name[len("flag."):], "Bool Duration Float64 Int Int64 String Uint Uint64"):
		c.report(star.Pos(), "flagDeref", "immediate deref in %s is most likely an error; consider using %sVar",
			c.text(star), name)
	}
}

func (c checker) newDeref(star *ast.StarExpr, call *ast.CallExpr) {
	t := c.TypesInfo.TypeOf(call.Args[0])
	name := c.text(call.Args[0])
	var zero string

	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch {
		case u.Info()&types.IsBoolean != 0:
			zero = "false"
		case u.Info()&types.IsString != 0:
			zero = `""`
		case u.Info()&types.IsFloat != 0:
			zero = "0.0"
		case u.Kind() == types.UnsafePointer:
			zero = "nil"
		default:
			zero = "0"
		}

		// An untyped constant alone would give another type.
		if !oneOf(name, "bool int string float64") {
			zero = name + "(" + zero + ")"
		}
	case *types.Struct, *types.Array:
		zero = name + "{}"
	case *types.Pointer:
		zero = name + "(nil)"
		if strings.HasPrefix(name, "*") {
			zero = "(" + name + ")(nil)"
		}
	case *types.Slice, *types.Map:
		zero = name + "(nil)"
	case *types.Interface:
		// A type parameter has no zero value to write.
		if _, generic := types.Unalias(t).(*types.TypeParam); generic {
			return
		}

		zero = name + "(nil)"
	default:
		return
	}

	c.report(star.Pos(), "newDeref", "replace `%s` with `%s`", c.text(star), zero)
}

// derefSelector reports (*p).f, which p.f says too.
func (c checker) derefSelector(sel *ast.SelectorExpr) {
	star := parenthesizedStar(sel.X)
	if star == nil {
		return
	}

	s := c.TypesInfo.Selections[sel]
	if s == nil {
		return
	}

	if c.selectsWithout(star.X, s) {
		x := c.text(star.X)
		if _, again := star.X.(*ast.StarExpr); again {
			x = "(" + x + ")"
		}

		c.report(sel.Pos(), "underef", "could simplify %s to %s.%s", c.text(sel), x, sel.Sel.Name)
	}
}

// selectsWithout reports whether p.f means (*p).f. A method with a pointer
// receiver is left alone.
func (c checker) selectsWithout(p ast.Expr, s *types.Selection) bool {
	fn, method := s.Obj().(*types.Func)
	if !method {
		return c.pointsTo(p, (*types.Struct)(nil))
	}

	// A named pointer type has no methods of what it points to.
	ptr, ok := types.Unalias(c.TypesInfo.TypeOf(p)).(*types.Pointer)
	if !ok {
		return false
	}

	switch ptr.Elem().Underlying().(type) {
	case *types.Pointer, *types.Interface:
		return false
	}

	_, byPointer := fn.Signature().Recv().Type().(*types.Pointer)

	return !byPointer
}

func (c checker) index(index *ast.IndexExpr) {
	c.lengthIndex(index)

	star := parenthesizedStar(index.X)
	if star != nil && c.pointsTo(star.X, (*types.Array)(nil)) {
		c.report(index.Pos(), "underef", "could simplify %s to %s[%s]", c.text(index), c.text(star.X), c.text(index.Index))
	}
}

func parenthesizedStar(e ast.Expr) *ast.StarExpr {
	paren, ok := e.(*ast.ParenExpr)
	if !ok {
		return nil
	}

	star, _ := paren.X.(*ast.StarExpr)

	return star
}

// pointsTo reports whether p is a pointer to a type whose underlying type is of
// the kind of want.
func (c checker) pointsTo(p ast.Expr, want types.Type) bool {
	ptr, ok := c.TypesInfo.TypeOf(p).Underlying().(*types.Pointer)
	if !ok {
		return false
	}

	switch want.(type) {
	case *types.Struct:
		_, ok = ptr.Elem().Underlying().(*types.Struct)
	case *types.Array:
		_, ok = ptr.Elem().Underlying().(*types.Array)
	}

	return ok
}

func (c checker) slice(s *ast.SliceExpr) {
	c.nestedIndex(s)

	if s.Low != nil || s.High != nil {
		return
	}

	// A named type may be sliced to lose its name.
	switch t := types.Unalias(c.TypesInfo.TypeOf(s.X)).(type) {
	case *types.Slice:
	case *types.Basic:
		if t.Info()&types.IsString == 0 {
			return
		}
	default:
		return
	}

	c.report(s.Pos(), "unslice", "could simplify %s to %s", c.text(s), c.text(s.X))
}

// assertion reports an assertion to the type a value has. With comma-ok it
// tells nil apart, so it stays.
func (c checker) assertion(a *ast.TypeAssertExpr) {
	if a.Type == nil {
		return
	}

	to := c.TypesInfo.TypeOf(a.Type)
	if types.Identical(c.TypesInfo.TypeOf(a.X), to) && types.Identical(c.TypesInfo.TypeOf(a), to) {
		c.report(a.Pos(), "sloppyTypeAssert", "type assertion from/to types are identical")
	}
}

// lambda reports a function literal that only passes its parameters on.
func (c checker) lambda(lit *ast.FuncLit) {
	if len(lit.Body.List) != 1 {
		return
	}

	ret, ok := lit.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return
	}

	call, ok := ret.Results[0].(*ast.CallExpr)
	if !ok || !c.plainFunc(call.Fun) || !types.Identical(c.TypesInfo.TypeOf(lit), c.TypesInfo.TypeOf(call.Fun)) {
		return
	}

	var params []*ast.Ident
	for _, field := range lit.Type.Params.List {
		params = append(params, field.Names...)
	}

	// Without ... a variadic call passes the slice as one value.
	sig, ok := c.TypesInfo.TypeOf(lit).(*types.Signature)
	if !ok || sig.Variadic() != call.Ellipsis.IsValid() || len(params) != len(call.Args) {
		return
	}

	for i, arg := range call.Args {
		id, ok := arg.(*ast.Ident)
		if !ok || c.TypesInfo.Uses[id] != c.TypesInfo.Defs[params[i]] {
			return
		}
	}

	c.report(lit.Pos(), "unlambda", "replace `%s` with `%s`", c.text(lit), c.text(call.Fun))
}

// plainFunc reports whether fun can stand for itself as a value: a function
// that is not generic, or a method whose receiver cannot change.
func (c checker) plainFunc(fun ast.Expr) bool {
	id, ok := fun.(*ast.Ident)

	if sel, isSel := fun.(*ast.SelectorExpr); isSel {
		x, isIdent := sel.X.(*ast.Ident)
		if !isIdent {
			return false
		}

		switch obj := c.TypesInfo.Uses[x].(type) {
		case *types.PkgName:
			id, ok = sel.Sel, true
		case *types.Var:
			id, ok = sel.Sel, c.boundAsCalled(obj, sel)
		default:
			return false
		}
	}

	if !ok {
		return false
	}

	fn, isFunc := c.TypesInfo.Uses[id].(*types.Func)

	return isFunc && fn.Signature().TypeParams() == nil
}

// boundAsCalled reports whether the method value sel, which binds its receiver
// at once, calls what a later call through v would.
func (c checker) boundAsCalled(v *types.Var, sel *ast.SelectorExpr) bool {
	s := c.TypesInfo.Selections[sel]
	if s.Kind() != types.MethodVal || s.Indirect() {
		return false
	}

	switch v.Type().Underlying().(type) {
	case *types.Pointer, *types.Interface:
		return false
	}

	switch s.Obj().(*types.Func).Signature().Recv().Type().Underlying().(type) {
	case *types.Interface:
		return false
	case *types.Pointer:
		return true // the address of v is bound
	}

	return v.Parent() != c.Pkg.Scope() && !c.written(v)
}

// written reports whether something assigns to v or a part of it, or takes an
// address through which that can be done.
func (c checker) written(v *types.Var) bool {
	found := false
	mark := func(e ast.Expr) {
		found = found || e != nil && typeinfo.Holder(c.TypesInfo, e) == v
	}

	for _, file := range c.Files {
		if file.FileStart > v.Pos() || v.Pos() >= file.FileEnd {
			continue
		}

		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					// A ":=" that declares v is no change.
					if id, ok := lhs.(*ast.Ident); !ok || c.TypesInfo.Defs[id] == nil {
						mark(lhs)
					}
				}
			case *ast.IncDecStmt:
				mark(n.X)
			case *ast.RangeStmt:
				if n.Tok == token.ASSIGN {
					mark(n.Key)
					mark(n.Value)
				}
			case *ast.UnaryExpr:
				if n.Op == token.AND {
					mark(n.X)
				}
			case *ast.SliceExpr:
				mark(n.X)
			case *ast.SelectorExpr:
				if typeinfo.TakesAddress(c.TypesInfo, n) {
					mark(n.X)
				}
			}

			return !found
		})
	}

	return found
}

// mapKeys reports keys of a map literal that look mistyped.
func (c checker) mapKeys(lit *ast.CompositeLit) {
	if _, ok := c.TypesInfo.TypeOf(lit).Underlying().(*types.Map); !ok || len(lit.Elts) < 2 {
		return
	}

	var padded []ast.Expr

	seen := make(map[string]bool)

	for _, elt := range lit.Elts {
		key := elt.(*ast.KeyValueExpr).Key

		v := c.TypesInfo.Types[key].Value
		// Two NaN keys are two entries.
		if v == nil && c.pure(key) && !c.isFloat(key) {
			if seen[c.text(key)] {
				c.report(key.Pos(), "mapKey", "suspicious duplicate %s key", c.text(key))
			}

			seen[c.text(key)] = true
		}

		if v != nil && v.Kind() == constant.String {
			s := constant.StringVal(v)
			if strings.Trim(s, " ") != s {
				padded = append(padded, key)
			}
		}
	}

	// Several padded keys are likely meant so, and so is a blank one.
	if len(padded) != 1 {
		return
	}

	if s := constant.StringVal(c.TypesInfo.Types[padded[0]].Value); strings.Trim(s, " ") != "" {
		c.report(padded[0].Pos(), "mapKey", "suspicious whitespace in %s key", strconv.Quote(s))
	}
}
