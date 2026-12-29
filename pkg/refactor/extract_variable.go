package refactor

import (
	"bytes"
	"fmt"
	"go/ast"
	gotypes "go/types"
	"strings"

	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/go/ast/inspector"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// ExtractVariableOperation declares a variable with the value of an expression
// just before the statement holding it, and uses it there.
type ExtractVariableOperation struct {
	SourceFile   string
	StartLine    int
	EndLine      int
	VariableName string
	Expression   string
	Column       int // see types.ExtractVariableRequest
	Parser       *analysis.GoParser
}

func (op *ExtractVariableOperation) Validate(_ *types.Workspace) error {
	if op.SourceFile == "" {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "source file cannot be empty",
		}
	}

	if op.VariableName == "" {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "variable name cannot be empty",
		}
	}

	if op.Expression == "" {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "expression cannot be empty",
		}
	}

	if op.StartLine > op.EndLine {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "start line must be before or equal to end line",
		}
	}

	if !isValidGoIdentifierExtract(op.VariableName) {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: fmt.Sprintf("invalid Go identifier: %s", op.VariableName),
		}
	}

	return nil
}

func (op *ExtractVariableOperation) Execute(ws *types.Workspace) (*types.RefactoringPlan, error) {
	e, err := newEvaluator(ws, op.SourceFile, op.Parser)
	if err != nil {
		return nil, err
	}

	at, ok := op.find(e)
	if !ok {
		return nil, op.refuse("it is not an expression on lines %d-%d of %s", op.StartLine, op.EndLine, op.SourceFile)
	}

	stmt, ok := listStatement(at)
	if !ok {
		return nil, op.refuse("it is not inside a function")
	}

	why := op.obstacle(e, at, stmt)
	if why != "" {
		return nil, op.refuse("%s", why)
	}

	expr := e.text(at.Node())
	insert, _ := nodeOffsets(ws, stmt.Node())
	start, end := nodeOffsets(ws, at.Node())

	declare := types.Change{
		File:        e.file.Path,
		Start:       insert,
		End:         insert,
		NewText:     op.VariableName + " := " + expr + "\n" + lineIndent(e.file.OriginalContent, insert),
		Description: fmt.Sprintf("Declare extracted variable %s", op.VariableName),
	}
	replace := types.Change{
		File:        e.file.Path,
		Start:       start,
		End:         end,
		OldText:     expr,
		NewText:     op.VariableName,
		Description: fmt.Sprintf("Replace expression with variable %s", op.VariableName),
	}

	changes := []types.Change{declare, replace}
	if start == insert {
		replace.NewText = declare.NewText + replace.NewText
		changes = []types.Change{replace}
	}

	return e.singleFilePlan(op, "extracting variable "+op.VariableName, changes, op.Parser)
}

// lineIndent returns the white space that starts the line of offset, for the
// line a declaration inserted there pushes down.
func lineIndent(content []byte, offset int) string {
	line := content[bytes.LastIndexByte(content[:offset], '\n')+1 : offset]

	return string(line[:len(line)-len(bytes.TrimLeft(line, " \t"))])
}

func (op *ExtractVariableOperation) refuse(format string, args ...any) error {
	return &types.RefactorError{
		Type:    types.InvalidOperation,
		Message: fmt.Sprintf("cannot extract %s: ", op.Expression) + fmt.Sprintf(format, args...),
	}
}

// find returns the first value on the requested lines written as op.Expression.
func (op *ExtractVariableOperation) find(e *evaluator) (inspector.Cursor, bool) {
	want := strings.TrimSpace(op.Expression)

	for c := range e.root.Preorder() {
		expr, ok := c.Node().(ast.Expr)
		if ok && op.atColumn(e, expr) && e.line(expr.Pos()) >= op.StartLine && e.line(expr.End()) <= op.EndLine && e.info.Types[expr].IsValue() && e.text(expr) == want {
			return c, true
		}
	}

	return inspector.Cursor{}, false
}

func (op *ExtractVariableOperation) atColumn(e *evaluator, expr ast.Expr) bool {
	at := e.ws.FileSet.Position(expr.Pos())
	return op.Column == 0 || at.Line == op.StartLine && at.Column == op.Column
}

// listStatement returns the innermost statement around c that another one can
// be put before.
func listStatement(c inspector.Cursor) (inspector.Cursor, bool) {
	for ; c.Parent().Node() != nil; c = c.Parent() {
		switch c.ParentEdgeKind() {
		case edge.BlockStmt_List, edge.CaseClause_Body, edge.CommClause_Body:
			_, clause := c.Node().(*ast.CaseClause)
			_, comm := c.Node().(*ast.CommClause)

			if !clause && !comm {
				return c, true
			}
		}
	}

	return c, false
}

// obstacle explains why a variable declared before stmt cannot stand for the
// expression at at, or "".
func (op *ExtractVariableOperation) obstacle(e *evaluator, at, stmt inspector.Cursor) string {
	expr := at.Node().(ast.Expr)

	_, tuple := e.info.TypeOf(expr).(*gotypes.Tuple)
	if tuple {
		return "it is not a single value"
	}

	why := e.writeOrAliasAt(at)
	if why != "" {
		return "it " + why
	}

	why = e.nameObstacle(expr, stmt.Node().Pos(), nil)
	if why != "" {
		return why
	}

	if e.lookup(op.VariableName, stmt.Node().Pos()) != nil || e.lookup(op.VariableName, expr.Pos()) != nil {
		return op.VariableName + " is already declared"
	}

	why = constantPartObstacle(e, at)
	if why != "" {
		return why
	}

	effects := e.effectsOf(expr)

	switch {
	case effects[runs] || effects[reads] || effects[readsLocal]:
		return e.orderObstacle(expr, effects, stmt, at, nil)
	case effects[creates] && repeats(at, stmt):
		return "each iteration of the loop needs a new one"
	}

	return ""
}

// constantPartObstacle explains why the constant at at gives something else as
// a variable: constants are computed exactly and take the type of their context.
//
// Ceiling: integer constants that only fit in an int once the surrounding
// constant is computed are not noticed.
func constantPartObstacle(e *evaluator, at inspector.Cursor) string {
	if e.info.Types[at.Node().(ast.Expr)].Value == nil {
		return ""
	}

	whole := at

	for {
		parent := whole.Parent()

		expr, ok := parent.Node().(ast.Expr)
		if !ok || e.info.Types[expr].Value == nil {
			break
		}

		binary, isBinary := expr.(*ast.BinaryExpr)
		if isBinary && isComparison(binary.Op) {
			break
		}

		_, isCall := expr.(*ast.CallExpr)
		if isCall {
			break
		}

		whole = parent
	}

	expr := whole.Node().(ast.Expr)
	typ := gotypes.Default(e.info.TypeOf(expr))

	if whole != at && hasBasicInfo(typ, gotypes.IsFloat|gotypes.IsComplex) {
		return fmt.Sprintf("it is part of the constant %s, which Go computes exactly", e.text(expr))
	}

	own := e.ownType(at.Node().(ast.Expr))
	if whole.ParentEdgeKind() != edge.CallExpr_Args && !givesType(own, typ) {
		return fmt.Sprintf("a variable would have type %s, and %s is used as %s", gotypes.Default(own), e.text(expr), typ)
	}

	return ""
}
