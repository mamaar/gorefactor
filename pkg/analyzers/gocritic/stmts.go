package gocritic

import (
	"go/ast"
	"go/token"
	"go/types"
	"unicode"
	"unicode/utf8"

	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
)

func (c checker) assignment(a *ast.AssignStmt) {
	c.appendAssign(a)

	if a.Tok != token.ASSIGN || len(a.Lhs) != 1 || len(a.Rhs) != 1 {
		return
	}

	b, ok := a.Rhs[0].(*ast.BinaryExpr)
	if !ok || !c.pure(a.Lhs[0]) || !c.same(a.Lhs[0], b.X) {
		return
	}

	switch b.Op {
	case token.ADD, token.SUB, token.MUL, token.QUO, token.REM,
		token.AND, token.OR, token.XOR, token.SHL, token.SHR, token.AND_NOT:
	default:
		return
	}

	lhs := c.text(a.Lhs[0])
	short := lhs + " " + b.Op.String() + "= " + c.text(b.Y)

	if one, ok := b.Y.(*ast.BasicLit); ok && one.Value == "1" && (b.Op == token.ADD || b.Op == token.SUB) {
		short = lhs + b.Op.String() + b.Op.String()
	}

	c.report(a.Pos(), "assignOp", "replace `%s` with `%s`", c.text(a), short)
}

// appendAssign reports an append whose result goes elsewhere than to the slice
// it extends.
func (c checker) appendAssign(a *ast.AssignStmt) {
	if len(a.Lhs) != len(a.Rhs) {
		return
	}

	for i, rhs := range a.Rhs {
		call, ok := rhs.(*ast.CallExpr)
		if !ok || typeinfo.CalleeName(c.TypesInfo, call) != "append" || c.text(a.Lhs[i]) == "_" {
			continue
		}

		from := call.Args[0]

		switch from.(type) {
		case *ast.CallExpr, *ast.CompositeLit:
			continue
		}

		if s, ok := from.(*ast.SliceExpr); ok {
			// Appending to a slice of an array fills the array.
			if _, isArray := c.TypesInfo.TypeOf(s.X).Underlying().(*types.Array); isArray {
				continue
			}

			from = s.X
		}

		from = ast.Unparen(from)
		to := ast.Unparen(a.Lhs[i])

		// m[k] = append(v, x) stores a slice taken out of m before, and
		// x = append(y, x...) puts y in front of x.
		_, element := to.(*ast.IndexExpr)
		_, named := from.(*ast.Ident)

		stored := element && named
		if !stored && !c.same(to, from) && !c.prepends(call, to) {
			c.report(call.Pos(), "appendAssign", "append result not assigned to the same slice")
		}
	}
}

// prepends reports whether call appends all of to, or a slice of it.
func (c checker) prepends(call *ast.CallExpr, to ast.Expr) bool {
	if !call.Ellipsis.IsValid() {
		return false
	}

	last := call.Args[len(call.Args)-1]
	if s, ok := last.(*ast.SliceExpr); ok {
		last = s.X
	}

	return c.same(last, to)
}

// loopCondition reports a loop that counts up while it is above a bound.
func (c checker) loopCondition(loop *ast.ForStmt) {
	init, ok := loop.Init.(*ast.AssignStmt)
	if !ok || init.Tok != token.DEFINE || len(init.Lhs) != 1 || c.TypesInfo.Types[init.Rhs[0]].Value == nil {
		return
	}

	post, ok := loop.Post.(*ast.IncDecStmt)
	cond, isBinary := loop.Cond.(*ast.BinaryExpr)

	if !ok || !isBinary || post.Tok != token.INC || !c.same(post.X, init.Lhs[0]) {
		return
	}

	switch {
	case cond.Op == token.GTR && c.same(cond.X, init.Lhs[0]):
		c.report(loop.Pos(), "badCond", "`%s` in loop; probably meant `%s < %s`?",
			c.text(cond), c.text(cond.X), c.text(cond.Y))
	case cond.Op == token.LSS && c.same(cond.Y, init.Lhs[0]):
		c.report(loop.Pos(), "badCond", "`%s` in loop; probably meant `%s > %s`?",
			c.text(cond), c.text(cond.X), c.text(cond.Y))
	}
}

func (c checker) ifStmt(s *ast.IfStmt) {
	c.ifElseChain(s)

	block, ok := s.Else.(*ast.BlockStmt)
	if !ok {
		return
	}

	if c.same(s.Body, block) {
		c.report(s.Pos(), "dupBranchBody", "both branches in if statement have same body")
	}

	// Two branches that each hold one if are a balanced pair.
	if onlyIf(block) != nil && onlyIf(s.Body) == nil {
		inner := onlyIf(block)
		if inner.Else == nil && inner.Init == nil {
			c.report(block.Pos(), "elseif", "can replace 'else {if cond {}}' with 'else if cond {}'")
		}
	}
}

func onlyIf(block *ast.BlockStmt) *ast.IfStmt {
	if len(block.List) != 1 {
		return nil
	}

	s, _ := block.List[0].(*ast.IfStmt)

	return s
}

// ifElseChain reports a chain of three branches or more, or two and an else,
// where no if declares anything.
func (c checker) ifElseChain(s *ast.IfStmt) {
	if c.chained[s] || s.Init != nil {
		return
	}

	ifs, plain, last := 0, true, ast.Stmt(s)

	for next, ok := s, true; ok; next, ok = next.Else.(*ast.IfStmt) {
		c.chained[next] = true
		ifs++
		plain = plain && next.Init == nil
		last = next.Else
	}

	if plain && (ifs > 2 || ifs == 2 && last != nil) {
		c.report(s.Pos(), "ifElseChain", "rewrite if-else to switch statement")
	}
}

func (c checker) switchStmt(s *ast.SwitchStmt) {
	if tag, ok := s.Tag.(*ast.Ident); ok && c.TypesInfo.Uses[tag] == types.Universe.Lookup("true") {
		c.report(s.Pos(), "switchTrue", "replace 'switch true {}' with 'switch {}'")
	}

	c.defaultCase(s.Body)
	c.duplicateCases(s.Body)
	c.singleCase(s, s.Body)
}

func (c checker) typeSwitch(s *ast.TypeSwitchStmt) {
	c.defaultCase(s.Body)
	c.singleCase(s, s.Body)
	c.caseOrder(s.Body)
	c.typeSwitchVar(s)
}

func (c checker) defaultCase(body *ast.BlockStmt) {
	for i, stmt := range body.List {
		if clause := stmt.(*ast.CaseClause); clause.List == nil && i > 0 && i < len(body.List)-1 {
			c.report(clause.Pos(), "defaultCaseOrder", "consider to make `default` case as first or as last case")
		}
	}
}

// duplicateCases reports a value or communication that two cases of body name.
func (c checker) duplicateCases(body *ast.BlockStmt) {
	seen := make(map[string]bool)

	check := func(n ast.Node) {
		text := c.text(n)
		if comm, ok := n.(*ast.ExprStmt); ok {
			text = c.text(comm.X)
		}

		if seen[text] {
			c.report(n.Pos(), "dupCase", "'case %s' is duplicated", text)
		}

		seen[text] = true
	}

	for _, stmt := range body.List {
		switch clause := stmt.(type) {
		case *ast.CaseClause:
			for _, e := range clause.List {
				check(e)
			}
		case *ast.CommClause:
			if clause.Comm != nil {
				check(clause.Comm)
			}
		}
	}
}

func (c checker) singleCase(s ast.Stmt, body *ast.BlockStmt) {
	if len(body.List) != 1 {
		return
	}

	clause := body.List[0].(*ast.CaseClause)

	switch {
	case clause.List == nil:
		c.report(s.Pos(), "singleCaseSwitch", "found switch with default case only")
	case len(clause.List) == 1 && !breaksOut(clause):
		c.report(s.Pos(), "singleCaseSwitch", "should rewrite switch statement to if statement")
	}
}

// breaksOut reports whether clause holds a break that leaves its switch, which
// an if statement would not take.
func breaksOut(clause *ast.CaseClause) bool {
	found := false

	for _, stmt := range clause.Body {
		ast.Inspect(stmt, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.FuncLit:
				return false
			case *ast.BranchStmt:
				found = found || n.Tok == token.BREAK && n.Label == nil
			}

			return !found
		})
	}

	return found
}

// caseOrder reports a case that an earlier interface case takes over.
func (c checker) caseOrder(body *ast.BlockStmt) {
	var interfaces []types.Type

	for _, stmt := range body.List {
		var declared []types.Type

		for _, e := range stmt.(*ast.CaseClause).List {
			t := c.TypesInfo.TypeOf(e)
			if t == types.Typ[types.UntypedNil] {
				continue
			}

			for _, earlier := range interfaces {
				if types.Implements(t, earlier.Underlying().(*types.Interface)) {
					c.report(e.Pos(), "caseOrder", "case %s must go before the %s case",
						c.text(e), types.TypeString(earlier, types.RelativeTo(c.Pkg)))

					break
				}
			}

			// What a type parameter covers is not known.
			if _, param := types.Unalias(t).(*types.TypeParam); !param && types.IsInterface(t) {
				declared = append(declared, t)
			}
		}

		interfaces = append(interfaces, declared...)
	}
}

// typeSwitchVar reports cases that assert the type the switch has just found.
func (c checker) typeSwitchVar(s *ast.TypeSwitchStmt) {
	guard, ok := s.Assign.(*ast.ExprStmt)
	if !ok {
		return
	}

	x := ast.Unparen(guard.X).(*ast.TypeAssertExpr).X
	cases := 0

	for _, stmt := range s.Body.List {
		clause := stmt.(*ast.CaseClause)
		if len(clause.List) != 1 {
			continue
		}

		t := c.TypesInfo.TypeOf(clause.List[0])
		found := false

		ast.Inspect(clause, func(n ast.Node) bool {
			a, ok := n.(*ast.TypeAssertExpr)
			found = found || ok && a.Type != nil && c.same(a.X, x) && types.Identical(c.TypesInfo.TypeOf(a.Type), t)

			return !found
		})

		if found {
			cases++
		}
	}

	switch {
	case cases == 1:
		c.report(s.Pos(), "typeSwitchVar", "1 case can benefit from type switch with assignment")
	case cases > 1:
		c.report(s.Pos(), "typeSwitchVar", "%d cases can benefit from type switch with assignment", cases)
	}
}

// statements reports what only neighbouring statements show.
func (c checker) statements(list []ast.Stmt) {
	for i := range list {
		c.valueSwap(list[i:])
		c.uncheckedIndex(list[i:])
		c.cut(list[i:])
	}
}

// valueSwap reports tmp := x; x = y; y = tmp at the start of list.
func (c checker) valueSwap(list []ast.Stmt) {
	if len(list) < 3 {
		return
	}

	var lhs, rhs [3]ast.Expr

	for i, tok := range []token.Token{token.DEFINE, token.ASSIGN, token.ASSIGN} {
		a, ok := list[i].(*ast.AssignStmt)
		if !ok || a.Tok != tok || len(a.Lhs) != 1 || len(a.Rhs) != 1 {
			return
		}

		lhs[i], rhs[i] = a.Lhs[0], a.Rhs[0]
	}

	x, y := rhs[0], rhs[1]
	if c.same(lhs[1], x) && c.same(lhs[2], y) && c.same(rhs[2], lhs[0]) && !c.reads(list[3:], lhs[0]) {
		c.report(list[0].Pos(), "valSwap", "can re-write as `%s, %s = %s, %s`", c.text(x), c.text(y), c.text(y), c.text(x))
	}
}

// reads reports whether a statement of list names the variable that id declares.
func (c checker) reads(list []ast.Stmt, id ast.Expr) bool {
	name, ok := id.(*ast.Ident)
	if !ok {
		return false
	}

	obj := c.TypesInfo.ObjectOf(name)
	found := false

	for _, stmt := range list {
		ast.Inspect(stmt, func(n ast.Node) bool {
			use, ok := n.(*ast.Ident)
			found = found || ok && c.TypesInfo.Uses[use] == obj

			return !found
		})
	}

	return found
}

func (c checker) capitalized(fn *ast.FuncDecl) {
	// Without a body the names are only documentation.
	if fn.Body == nil {
		return
	}

	for _, fields := range []*ast.FieldList{fn.Recv, fn.Type.Params, fn.Type.Results} {
		if fields == nil {
			continue
		}

		for _, field := range fields.List {
			for _, name := range field.Names {
				if r, _ := utf8.DecodeRuneInString(name.Name); unicode.IsUpper(r) {
					c.report(name.Pos(), "captLocal", "`%s' should not be capitalized", name.Name)
				}
			}
		}
	}
}

// exitAfterDefer reports the first call of fn that exits after a defer, which
// then never runs. Function literals are left out.
func (c checker) exitAfterDefer(fn *ast.FuncDecl) {
	if fn.Body == nil {
		return
	}

	var deferred *ast.DeferStmt

	done := false

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.DeferStmt:
			deferred = n
			return false
		case *ast.CallExpr:
			name := typeinfo.CalleeName(c.TypesInfo, n)
			if !done && deferred != nil && oneOf(name, "os.Exit log.Fatal log.Fatalf log.Fatalln") {
				done = true

				c.report(n.Pos(), "exitAfterDefer", "%s will exit, and `defer %s` will not run", name, c.deferred(deferred.Call))
			}
		}

		return !done
	})
}

// deferred returns the call of a defer, with the body of a literal left out.
func (c checker) deferred(call *ast.CallExpr) string {
	if lit, ok := call.Fun.(*ast.FuncLit); ok {
		return c.text(lit.Type) + "{...}(...)"
	}

	return c.text(call)
}
