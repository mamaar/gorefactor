package refactor

import (
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"slices"

	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/go/ast/inspector"

	"github.com/mamaar/gorefactor/pkg/analyzers/stmtfacts"
	"github.com/mamaar/gorefactor/pkg/types"
)

// ExtractVariableAllOperation declares a variable with the value of an
// expression and uses it wherever its function writes that expression.
type ExtractVariableAllOperation struct {
	ExtractVariableOperation
}

func (op *ExtractVariableAllOperation) Execute(ws *types.Workspace) (*types.RefactoringPlan, error) {
	e, err := newEvaluator(ws, op.SourceFile, op.Parser)
	if err != nil {
		return nil, err
	}

	at, ok := op.find(e)
	if !ok {
		return nil, op.refuse("it is not an expression on lines %d-%d of %s", op.StartLine, op.EndLine, op.SourceFile)
	}

	body, ok := functionBody(at)
	if !ok {
		return nil, op.refuse("it is not inside a function")
	}

	found := e.occurrences(body, at.Node().(ast.Expr))

	stmt, last, ok := holdingAll(found)
	if !ok {
		return nil, op.refuse("it is not inside a function")
	}

	why := op.obstacleToAll(e, body, found, stmt, last)
	if why != "" {
		return nil, op.refuse("%s", why)
	}

	expr := e.text(found[0].Node())
	insert, _ := nodeOffsets(ws, stmt.Node())
	declare := op.VariableName + " := " + expr + "\n" + lineIndent(e.file.OriginalContent, insert)

	changes := []types.Change{{
		File: e.file.Path, Start: insert, End: insert, NewText: declare,
		Description: "Declare extracted variable " + op.VariableName,
	}}

	for _, c := range found {
		start, end := nodeOffsets(ws, c.Node())
		use := types.Change{
			File: e.file.Path, Start: start, End: end, OldText: e.text(c.Node()), NewText: op.VariableName,
			Description: "Replace expression with variable " + op.VariableName,
		}

		if start == insert {
			use.NewText, changes = declare+use.NewText, changes[1:]
		}

		changes = append(changes, use)
	}

	return e.singleFilePlan(op, "extracting variable "+op.VariableName, changes, op.Parser)
}

// functionBody returns the body of the outermost function around c.
func functionBody(c inspector.Cursor) (body inspector.Cursor, ok bool) {
	for ; c.Parent().Node() != nil; c = c.Parent() {
		kind := c.ParentEdgeKind()
		if kind == edge.FuncDecl_Body || kind == edge.FuncLit_Body {
			body, ok = c, true
		}
	}

	return body, ok
}

// occurrences returns the values within body that are written as expr and name
// the same.
func (e *evaluator) occurrences(body inspector.Cursor, expr ast.Expr) []inspector.Cursor {
	var found []inspector.Cursor

	for _, o := range Occurrences(body.Node(), expr, func(a, b *ast.Ident) bool { return e.info.Uses[a] == e.info.Uses[b] }) {
		if !e.info.Types[o].IsValue() {
			continue
		}

		c, ok := body.FindNode(o)
		if ok {
			found = append(found, c)
		}
	}

	return found
}

// holdingAll returns the statements that hold the first and the last of found
// in the innermost list that holds them all.
func holdingAll(found []inspector.Cursor) (first, last inspector.Cursor, ok bool) {
	end := found[len(found)-1].Node().End()

	for first, ok = listStatement(found[0]); ok; first, ok = listStatement(first.Parent()) {
		if end <= first.Parent().Node().End() {
			break
		}
	}

	if !ok {
		return first, last, false
	}

	last = first
	for next, more := last.NextSibling(); more && next.Node().Pos() < end; next, more = next.NextSibling() {
		last = next
	}

	return first, last, true
}

// obstacleToAll explains why one variable declared before stmt cannot stand for
// all of found, the last of which is in the statement last, or "".
func (op *ExtractVariableAllOperation) obstacleToAll(
	e *evaluator, body inspector.Cursor, found []inspector.Cursor, stmt, last inspector.Cursor,
) string {
	first := found[0]
	expr := first.Node().(ast.Expr)
	typ := e.info.TypeOf(expr)

	if _, tuple := typ.(*gotypes.Tuple); tuple {
		return "it is not a single value"
	}

	// A condition keeps its untyped bool.
	typ = gotypes.Default(typ)

	effects := e.effectsOf(expr)

	switch {
	case effects[runs]:
		return "it calls a function"
	case effects[creates] || e.createsFunction(expr):
		return "it makes a new value each time, or is a method value"
	}

	own := e.ownType(expr)

	for _, c := range found {
		o := c.Node().(ast.Expr)
		line := e.line(o.Pos())

		if !gotypes.Identical(gotypes.Default(e.info.TypeOf(o)), typ) || e.info.Types[o].Value == nil && !givesType(own, typ) {
			return fmt.Sprintf("line %d uses it as another type than a variable would have", line)
		}

		why := e.writeOrAliasAt(c)
		if why != "" {
			return fmt.Sprintf("it %s at line %d", why, line)
		}

		why = constantPartObstacle(e, c)
		if why != "" {
			return why
		}
	}

	why := e.nameObstacle(expr, stmt.Node().Pos(), nil)
	if why != "" {
		return why
	}

	if e.lookup(op.VariableName, stmt.Node().Pos()) != nil {
		return op.VariableName + " is already declared"
	}

	for c := range body.Preorder((*ast.BranchStmt)(nil)) {
		if c.Node().(*ast.BranchStmt).Tok == token.GOTO {
			return "the function has a goto"
		}
	}

	why = e.changeObstacle(body, found, stmt, last)
	if why != "" {
		return why
	}

	// What may panic is declared only where it is evaluated anyway.
	if effects[reads] {
		return e.orderObstacle(expr, effects, stmt, first, nil)
	}

	return ""
}

// createsFunction reports whether expr holds a function literal or a method
// value, each of which is a new value when evaluated.
func (e *evaluator) createsFunction(expr ast.Expr) bool {
	found := false

	ast.Inspect(expr, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			found = true
		case *ast.SelectorExpr:
			sel := e.info.Selections[n]
			found = found || sel != nil && sel.Kind() == gotypes.MethodVal
		}

		return !found
	})

	return found
}

// changeObstacle explains why the value of found may differ between stmt and
// last, the statements it is used in, or "".
func (e *evaluator) changeObstacle(body inspector.Cursor, found []inspector.Cursor, stmt, last inspector.Cursor) string {
	expr := found[0].Node().(ast.Expr)
	from, to := stmt.Node().Pos(), last.Node().End()
	locals := e.localsOf(expr)
	// shared is set when something else than an assignment of a local's own
	// name may change the value: a call, or a write through a pointer.
	indirect := e.readsShared(expr)
	shared := indirect

	for _, v := range locals {
		shared = shared || e.changes(v) && stmtfacts.Captures(e.info, e.file.AST, v)
	}

	// A function literal may run at any time after it is made.
	deferred := slices.ContainsFunc(found, func(c inspector.Cursor) bool {
		for ; c != stmt.Parent(); c = c.Parent() {
			if c.ParentEdgeKind() == edge.FuncLit_Body {
				return true
			}
		}

		return false
	})
	if deferred && (indirect || slices.ContainsFunc(locals, e.changes)) {
		return fmt.Sprintf("%s is used in a function literal, and what it reads changes", e.text(expr))
	}

	for c := range body.Preorder() {
		n := c.Node()
		if n.Pos() < from || n.End() > to {
			continue
		}

		id, ok := n.(*ast.Ident)
		if ok {
			v, _ := e.info.Uses[id].(*gotypes.Var)
			if slices.Contains(locals, v) && e.writeOrAliasAt(c) != "" {
				return fmt.Sprintf("%s may change at line %d", e.text(expr), e.line(n.Pos()))
			}
		}

		if shared && e.mayWrite(n) {
			return fmt.Sprintf("%s may change at line %d", e.text(expr), e.line(n.Pos()))
		}
	}

	return ""
}

// localsOf returns the local variables that expr names.
func (e *evaluator) localsOf(expr ast.Expr) []*gotypes.Var {
	var out []*gotypes.Var

	inspectIdents(expr, func(id *ast.Ident) {
		v, ok := e.info.Uses[id].(*gotypes.Var)
		if ok && !v.IsField() && v.Parent() != v.Pkg().Scope() {
			out = append(out, v)
		}
	})

	return out
}

// readsShared reports whether evaluating expr reads a package variable, or
// memory that it reaches through a pointer, a slice, a map or a channel.
func (e *evaluator) readsShared(expr ast.Expr) bool {
	return e.readsMemory(expr, func(*gotypes.Var) bool { return true })
}

// readsMemory is readsShared for the package variables that changes holds for.
func (e *evaluator) readsMemory(expr ast.Expr, changes func(*gotypes.Var) bool) bool {
	found := false

	isA := func(x ast.Expr, kinds func(gotypes.Type) bool) bool { return kinds(e.info.TypeOf(x).Underlying()) }
	reference := func(t gotypes.Type) bool {
		switch t.(type) {
		case *gotypes.Slice, *gotypes.Map, *gotypes.Pointer, *gotypes.Chan, *gotypes.Interface:
			return true
		}

		return false
	}

	ast.Inspect(expr, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.UnaryExpr:
			_, variable := ast.Unparen(n.X).(*ast.Ident)
			if n.Op == token.AND && variable {
				return false // the address of a variable stays the same
			}
		case *ast.Ident:
			v, ok := e.info.Uses[n].(*gotypes.Var)
			found = found || ok && !v.IsField() && v.Parent() == v.Pkg().Scope() && changes(v)
		case *ast.StarExpr:
			found = found || e.info.Types[n].IsValue()
		case *ast.SelectorExpr:
			sel := e.info.Selections[n]
			found = found || sel != nil && dereferences(sel)
		case *ast.IndexExpr:
			// A type parameter may stand for a slice or map.
			found = found || isA(n.X, reference)
		case *ast.CallExpr:
			id, _ := ast.Unparen(n.Fun).(*ast.Ident)

			switch {
			case e.info.Types[n.Fun].IsType():
				found = found || isA(n.Args[0], reference)
			case id != nil && (id.Name == "len" || id.Name == "cap"):
				found = found || isA(n.Args[0], func(t gotypes.Type) bool {
					switch t.(type) {
					case *gotypes.Map, *gotypes.Chan, *gotypes.Interface:
						return true
					}

					return false
				})
			}
		}

		return !found
	})

	return found
}

// mayWrite reports whether n may write memory other than a local variable it
// names, or let another goroutine do so.
func (e *evaluator) mayWrite(n ast.Node) bool {
	// beyond reports whether x is written through something else than its name.
	beyond := func(x ast.Expr) bool {
		id, ok := ast.Unparen(x).(*ast.Ident)
		if !ok {
			return x != nil
		}

		v, _ := e.info.ObjectOf(id).(*gotypes.Var)

		return v != nil && (v.Parent() == v.Pkg().Scope() || stmtfacts.Captures(e.info, e.file.AST, v))
	}

	switch n := n.(type) {
	case *ast.AssignStmt:
		return slices.ContainsFunc(n.Lhs, beyond)
	case *ast.IncDecStmt:
		return beyond(n.X)
	case *ast.RangeStmt:
		switch e.info.TypeOf(n.X).Underlying().(type) {
		case *gotypes.Chan, *gotypes.Signature:
			return true
		}

		return n.Tok == token.ASSIGN && (beyond(n.Key) || beyond(n.Value))
	case *ast.UnaryExpr:
		return n.Op == token.ARROW
	case *ast.SendStmt, *ast.SelectStmt:
		return true
	case *ast.CallExpr:
		if e.info.Types[n.Fun].IsType() {
			return false
		}

		id, _ := ast.Unparen(n.Fun).(*ast.Ident)
		if id == nil || !e.info.Types[n.Fun].IsBuiltin() {
			return true
		}

		switch id.Name {
		case "len", "cap", "min", "max", "real", "imag", "complex", "new", "make", "panic", "print", "println":
			return false
		}

		return true
	}

	return false
}
