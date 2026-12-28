// Package wsl finds statements that should be separated by a blank line, and
// blank lines that should not be there, as wsl_v5 does without its decl check.
package wsl

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/filedata"
)

// Analyzer reports a statement written directly under one it does not belong
// with, and blank lines at the edges of a block or before an error check.
var Analyzer = &analysis.Analyzer{
	Name:             "wsl_v5",
	RunDespiteErrors: true,
	Doc:              "detects missing and unnecessary blank lines",
	Requires:         []*analysis.Analyzer{filedata.Analyzer},
	Run:              run,
}

// branchMaxLines is the longest block a return or branch need not stand out in.
const branchMaxLines = 2

type checker struct {
	pass     *analysis.Pass
	file     *ast.File
	lines    [][]byte
	reported map[token.Pos]bool
}

func run(pass *analysis.Pass) (any, error) {
	content := pass.ResultOf[filedata.Analyzer].(*filedata.Data).Content

	for _, file := range pass.Files {
		c := &checker{
			pass:     pass,
			file:     file,
			lines:    bytes.Split(content[file], []byte("\n")),
			reported: make(map[token.Pos]bool),
		}
		c.check()
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

func (c *checker) check() {
	// The bodies of switches, whose end may stand apart.
	switches := make(map[*ast.BlockStmt]bool)

	ast.Inspect(c.file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SwitchStmt:
			switches[n.Body] = true
		case *ast.TypeSwitchStmt:
			switches[n.Body] = true
		case *ast.BlockStmt:
			c.leading(n.Lbrace, n.List)

			if !switches[n] {
				c.trailing(n)
			}

			c.statements(n.List)
		case *ast.CaseClause:
			c.leading(n.Colon, n.Body)
			c.statements(n.Body)
		case *ast.CommClause:
			c.leading(n.Colon, n.Body)
			c.statements(n.Body)
		}

		return true
	})
}

// line is the line of pos in the file, whatever a //line directive says.
func (c *checker) line(pos token.Pos) int {
	return c.pass.Fset.PositionFor(pos, false).Line
}

func (c *checker) blank(line int) bool {
	return len(bytes.TrimSpace(c.lines[line-1])) == 0
}

// report says message once for pos.
func (c *checker) report(pos token.Pos, message string) {
	if !c.reported[pos] {
		c.reported[pos] = true
		c.pass.Reportf(pos, "%s", message)
	}
}

func (c *checker) missing(at ast.Node, why string, args ...any) {
	c.report(at.Pos(), "missing whitespace above this line ("+fmt.Sprintf(why, args...)+")")
}

func (c *checker) unnecessary(line int, check string) {
	c.report(c.pass.Fset.File(c.file.FileStart).LineStart(line), "unnecessary whitespace ("+check+")")
}

// leading reports a blank line after the start of a block, or between its
// comment and first statement.
func (c *checker) leading(open token.Pos, list []ast.Stmt) {
	if len(list) == 0 {
		return
	}

	after, before := c.line(open)+1, c.line(list[0].Pos())-1

	if after > before {
		return
	}

	// One blank line on each side of a comment counts twice.
	for _, line := range []int{after, before} {
		if c.blank(line) {
			c.unnecessary(line, "leading-whitespace")
		}
	}
}

func (c *checker) trailing(block *ast.BlockStmt) {
	if len(block.List) == 0 {
		return
	}

	before := c.line(block.Rbrace) - 1
	if before > c.line(block.List[len(block.List)-1].End()-1) && c.blank(before) {
		c.unnecessary(before, "trailing-whitespace")
	}
}

// cuddled reports whether no line separates b from a, which comes before it.
func (c *checker) cuddled(a, b ast.Stmt) bool {
	return c.line(b.Pos())-c.line(a.End()-1) == 1
}

func (c *checker) statements(list []ast.Stmt) {
	for i, stmt := range list {
		if i == 0 {
			continue
		}

		prev := list[i-1]
		c.errorCheck(prev, stmt)

		if !c.cuddled(list[i-1], stmt) {
			continue
		}

		switch s := stmt.(type) {
		case *ast.IfStmt:
			c.block(list, i, "if")
		case *ast.ForStmt:
			c.block(list, i, "for")
		case *ast.RangeStmt:
			c.block(list, i, "range")
		case *ast.SwitchStmt:
			c.block(list, i, "switch")
		case *ast.TypeSwitchStmt:
			c.block(list, i, "type-switch")
		case *ast.SelectStmt:
			c.block(list, i, "select")
		case *ast.SendStmt:
			c.block(list, i, "send")
		case *ast.GoStmt:
			c.call(list, i, "go")
		case *ast.DeferStmt:
			c.call(list, i, "defer")
		case *ast.ExprStmt:
			c.expression(labeledAssign(prev), s)
		case *ast.AssignStmt:
			c.assignment(prev, s, "assign")
		case *ast.IncDecStmt:
			c.assignment(prev, s, "inc-dec")
		case *ast.ReturnStmt:
			c.jump(list, s, "return")
		case *ast.BranchStmt:
			c.jump(list, s, "branch")
		case *ast.LabeledStmt:
			c.missing(s, "never cuddle label")
		}
	}
}

// labeledAssign returns the assignment a label is on, or stmt. A block or call
// may stand on it, another assignment may not.
func labeledAssign(stmt ast.Stmt) ast.Stmt {
	l, ok := stmt.(*ast.LabeledStmt)
	if ok && assigns(l.Stmt) {
		return l.Stmt
	}

	return stmt
}

// block checks a statement that only a variable it uses may stand on.
func (c *checker) block(list []ast.Stmt, i int, name string) {
	prev, stmt := labeledAssign(list[i-1]), list[i]

	switch {
	case isCall(prev, "Lock", "TryLock", "RWLock"):
	case !assigns(prev):
		c.missing(stmt, "invalid statement above %s", name)
	default:
		c.shared(list, i, name)
	}
}

// call checks a go or defer statement.
func (c *checker) call(list []ast.Stmt, i int, name string) {
	prev := list[i-1]

	switch prev.(type) {
	case *ast.GoStmt:
		if name == "go" {
			return
		}
	case *ast.DeferStmt:
		if name == "defer" {
			return
		}
	case *ast.IfStmt:
		if name == "defer" && c.afterCheck(list[:i], list[i]) {
			return
		}
	}

	if !isCall(prev, "Lock", "TryLock", "RWLock") {
		c.shared(list, i, name)
	}
}

// isCallLike reports whether stmt is a call, on its own or deferred.
func isCallLike(stmt ast.Stmt) bool {
	switch stmt.(type) {
	case *ast.ExprStmt, *ast.DeferStmt, *ast.GoStmt:
		return true
	}

	return false
}

// afterCheck reports whether a defer may follow list: it ends in an if with
// statements on it, and either one of the nearest two is a call, only one is
// there, or one of them is used.
func (c *checker) afterCheck(list []ast.Stmt, deferred ast.Stmt) bool {
	n := len(list)
	if n < 2 || !c.cuddled(list[n-2], list[n-1]) {
		return false
	}

	if n < 3 || isCallLike(list[n-2]) || isCallLike(list[n-3]) || !c.cuddled(list[n-3], list[n-2]) {
		return true
	}

	used := c.header(deferred)

	for i := n - 2; i >= 0 && c.cuddled(list[i], list[i+1]); i-- {
		if overlap(c.header(list[i]), used) {
			return true
		}
	}

	return false
}

// shared checks that list[i] uses something of the statement it stands on, and
// that nothing else stands on that one.
func (c *checker) shared(list []ast.Stmt, i int, name string) {
	prev, stmt := list[i-1], list[i]

	used := c.header(stmt)
	switch first := firstInBlock(stmt).(type) {
	case nil:
	case *ast.SwitchStmt:
		// Its cases are too far down to count.
		for _, part := range []ast.Node{first.Init, first.Tag} {
			if part != nil {
				maps.Copy(used, c.header(part))
			}
		}
	case *ast.SelectStmt:
	default:
		maps.Copy(used, c.header(first))
	}

	switch {
	case !overlap(c.header(prev), used):
		c.missing(stmt, "no shared variables above %s", name)
	case i > 1 && c.cuddled(list[i-2], prev):
		c.missing(prev, "too many statements above %s", name)
	}
}

// firstInBlock returns the first statement of the body of stmt, if a variable
// that only it uses may stand on stmt.
func firstInBlock(stmt ast.Stmt) ast.Stmt {
	var body *ast.BlockStmt

	var call *ast.CallExpr

	switch s := stmt.(type) {
	case *ast.IfStmt:
		body = s.Body
	case *ast.ForStmt:
		body = s.Body
	case *ast.RangeStmt:
		body = s.Body
	case *ast.GoStmt:
		call = s.Call
	case *ast.DeferStmt:
		call = s.Call
	case *ast.SendStmt:
		if lit, ok := s.Value.(*ast.FuncLit); ok {
			body = lit.Body
		}
	}

	if call != nil {
		if lit, ok := call.Fun.(*ast.FuncLit); ok {
			body = lit.Body
		}
	}

	if body == nil || len(body.List) == 0 {
		return nil
	}

	return body.List[0]
}

func (c *checker) expression(prev ast.Stmt, stmt *ast.ExprStmt) {
	_, expr := prev.(*ast.ExprStmt)

	switch {
	case expr || isCall(stmt, "Unlock", "RWUnlock"):
	case !assigns(prev):
		c.missing(stmt, "invalid statement above expr")
	case !overlap(c.header(prev), c.header(stmt)):
		c.missing(stmt, "no shared variables above expr")
	}
}

func (c *checker) assignment(prev, stmt ast.Stmt, name string) {
	locked := isCall(prev, "Lock", "TryLock", "RWLock")
	if locked || assigns(prev) {
		call := c.appendCall(stmt)
		if call != nil && c.appendCall(prev) == nil && !overlap(c.header(prev), c.header(call)) {
			c.missing(stmt, "no shared variables above append")
		}

		return
	}

	_, expr := prev.(*ast.ExprStmt)
	if !expr || !overlap(c.header(prev), c.header(stmt)) {
		c.missing(stmt, "invalid statement above %s", name)
	}
}

// appendCall returns the call of append that stmt assigns, or nil.
func (c *checker) appendCall(stmt ast.Stmt) ast.Node {
	a, ok := stmt.(*ast.AssignStmt)
	if !ok || len(a.Rhs) != 1 {
		return nil
	}

	call, ok := a.Rhs[0].(*ast.CallExpr)
	if !ok {
		return nil
	}

	id, ok := call.Fun.(*ast.Ident)
	if !ok || c.pass.TypesInfo.Uses[id] != types.Universe.Lookup("append") {
		return nil
	}

	return call
}

// jump checks a return or branch statement of list.
func (c *checker) jump(list []ast.Stmt, stmt ast.Stmt, name string) {
	if c.line(list[len(list)-1].End()-1)-c.line(list[0].Pos())+1 > branchMaxLines {
		c.missing(stmt, "too many lines above %s", name)
	}
}

// errorCheck reports blank lines between the assignment of an error and the if
// that only compares it to nil.
func (c *checker) errorCheck(prev, stmt ast.Stmt) {
	check, ok := stmt.(*ast.IfStmt)
	if !ok || check.Init != nil || c.cuddled(prev, stmt) {
		return
	}

	cmp, ok := check.Cond.(*ast.BinaryExpr)
	if !ok || (cmp.Op != token.EQL && cmp.Op != token.NEQ) || !c.pass.TypesInfo.Types[cmp.Y].IsNil() {
		return
	}

	id, ok := cmp.X.(*ast.Ident)
	if !ok || !isError(c.pass.TypesInfo.TypeOf(id)) || !assignsName(prev, id.Name) {
		return
	}

	for _, group := range c.file.Comments {
		if group.Pos() < check.Pos() && c.line(group.Pos()) > c.line(prev.End()-1) {
			return
		}
	}

	c.unnecessary(c.line(prev.End()-1)+1, "err")
}

func isError(t types.Type) bool {
	return t != nil && types.Implements(t, types.Universe.Lookup("error").Type().Underlying().(*types.Interface))
}

func assignsName(stmt ast.Stmt, name string) bool {
	named := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)

		return ok && id.Name == name
	}

	switch s := stmt.(type) {
	case *ast.AssignStmt:
		return slices.ContainsFunc(s.Lhs, named)
	case *ast.DeclStmt:
		for _, spec := range s.Decl.(*ast.GenDecl).Specs {
			if v, ok := spec.(*ast.ValueSpec); ok {
				for _, id := range v.Names {
					if named(id) {
						return true
					}
				}
			}
		}
	}

	return false
}

// assigns reports whether stmt is an assignment or a declaration.
func assigns(stmt ast.Stmt) bool {
	switch stmt.(type) {
	case *ast.AssignStmt, *ast.IncDecStmt, *ast.DeclStmt:
		return true
	}

	return false
}

// isCall reports whether stmt calls a method of one of these names.
func isCall(stmt ast.Stmt, names ...string) bool {
	expr, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return false
	}

	call, ok := expr.X.(*ast.CallExpr)
	if !ok {
		return false
	}

	sel, ok := call.Fun.(*ast.SelectorExpr)

	return ok && slices.Contains(names, sel.Sel.Name)
}

func overlap(a, b map[string]bool) bool {
	for name := range a {
		if b[name] {
			return true
		}
	}

	return false
}

// header returns the names n uses outside the blocks it holds. Packages, types
// and the predeclared constants do not count.
func (c *checker) header(n ast.Node) map[string]bool {
	names := make(map[string]bool)

	add := func(n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BlockStmt:
				return false
			case *ast.Ident:
				if c.variable(n) {
					names[n.Name] = true
				}
			}

			return true
		})
	}

	switch s := n.(type) {
	case *ast.BlockStmt:
		for _, stmt := range s.List {
			maps.Copy(names, c.header(stmt))
		}
	case *ast.SwitchStmt:
		for _, part := range []ast.Node{s.Init, s.Tag} {
			if part != nil {
				add(part)
			}
		}

		for _, clause := range s.Body.List {
			for _, e := range clause.(*ast.CaseClause).List {
				add(e)
			}
		}
	case *ast.TypeSwitchStmt:
		if s.Init != nil {
			add(s.Init)
		}

		add(s.Assign)
	case *ast.SelectStmt:
		for _, clause := range s.Body.List {
			if comm := clause.(*ast.CommClause).Comm; comm != nil {
				add(comm)
			}
		}
	case *ast.IfStmt:
		for _, part := range []ast.Node{s.Init, s.Cond, s.Else} {
			switch part := part.(type) {
			case nil, *ast.BlockStmt:
			case *ast.IfStmt:
				maps.Copy(names, c.header(part))
			default:
				add(part)
			}
		}
	default:
		add(n)
	}

	return names
}

func (c *checker) variable(id *ast.Ident) bool {
	switch obj := c.pass.TypesInfo.ObjectOf(id).(type) {
	case *types.PkgName, *types.TypeName, *types.Nil:
		return false
	case *types.Const:
		return obj.Parent() != types.Universe
	}

	return id.Name != "_"
}
