package refactor

import (
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/go/ast/inspector"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// InlineVariableOperation puts the value of a local variable in place of its
// uses and removes the declaration.
type InlineVariableOperation struct {
	VariableName string
	SourceFile   string
	Line         int // of the declaration, 0 when the file has only one
	Parser       *analysis.GoParser
}

func (op *InlineVariableOperation) Type() types.OperationType {
	return types.InlineOperation
}

func (op *InlineVariableOperation) Validate(ws *types.Workspace) error {
	if op.VariableName == "" {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "variable name cannot be empty",
		}
	}

	if op.SourceFile == "" {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "source file cannot be empty",
		}
	}

	return nil
}

func (op *InlineVariableOperation) Description() string {
	return fmt.Sprintf("Inline variable '%s' in %s", op.VariableName, op.SourceFile)
}

func (op *InlineVariableOperation) Execute(ws *types.Workspace) (*types.RefactoringPlan, error) {
	e, err := newEvaluator(ws, op.SourceFile, op.Parser)
	if err != nil {
		return nil, err
	}

	d, err := op.declaration(e)
	if err != nil {
		return nil, err
	}

	why := d.obstacle()
	if why != "" {
		return nil, op.refuse("%s", why)
	}

	var changes []types.Change

	for _, use := range d.uses {
		text, why := d.textAt(use)
		if why != "" {
			return nil, op.refuse("%s", why)
		}

		start, end := nodeOffsets(ws, use.Node())
		changes = append(changes, types.Change{
			File:        e.file.Path,
			Start:       start,
			End:         end,
			OldText:     op.VariableName,
			NewText:     text,
			Description: fmt.Sprintf("Inline variable %s", op.VariableName),
		})
	}

	start, end := nodeOffsets(ws, d.remove)
	start, end = wholeLines(e.file.OriginalContent, start, end)

	changes = append(changes, types.Change{
		File:        e.file.Path,
		Start:       start,
		End:         end,
		OldText:     string(e.file.OriginalContent[start:end]),
		Description: fmt.Sprintf("Remove variable declaration %s", op.VariableName),
	})

	return e.singleFilePlan(op, "inlining variable "+op.VariableName, changes, op.Parser)
}

func (op *InlineVariableOperation) refuse(format string, args ...any) error {
	return &types.RefactorError{
		Type:    types.InvalidOperation,
		Message: fmt.Sprintf("cannot inline %s: ", op.VariableName) + fmt.Sprintf(format, args...),
	}
}

// localVariable is a variable declared on its own by a statement.
type localVariable struct {
	*evaluator
	obj    *gotypes.Var
	value  ast.Expr
	typ    ast.Expr         // as declared, or nil
	stmt   inspector.Cursor // the declaring statement
	remove ast.Node         // the part of it that declares obj
	last   bool             // nothing else is declared after obj in stmt
	uses   []inspector.Cursor
}

// declaration finds the one declaration op names.
func (op *InlineVariableOperation) declaration(e *evaluator) (*localVariable, error) {
	var found []inspector.Cursor
	var lines []string
	packageLevel := false

	for c := range e.root.Preorder((*ast.Ident)(nil)) {
		id := c.Node().(*ast.Ident)

		v, ok := e.info.Defs[id].(*gotypes.Var)
		if !ok || id.Name != op.VariableName || op.Line != 0 && e.line(id.Pos()) != op.Line {
			continue
		}

		kind := c.ParentEdgeKind()

		switch {
		case kind != edge.AssignStmt_Lhs && kind != edge.ValueSpec_Names:
		case v.Parent() == e.typesPkg.Scope():
			packageLevel = true
		default:
			found = append(found, c)
			lines = append(lines, strconv.Itoa(e.line(id.Pos())))
		}
	}

	switch {
	case len(found) > 1:
		return nil, op.refuse("it is declared on lines %s; pass line to pick one", strings.Join(lines, ", "))
	case len(found) == 0 && packageLevel:
		return nil, op.refuse("it is declared at package level, and only local variables can be inlined")
	case len(found) == 0 && op.Line != 0:
		return nil, op.refuse("no local variable %s is declared with a value on line %d of %s", op.VariableName, op.Line, op.SourceFile)
	case len(found) == 0:
		return nil, op.refuse("no local variable %s is declared with a value in %s", op.VariableName, op.SourceFile)
	}

	return op.localVariable(e, found[0])
}

// localVariable describes the variable that the identifier at name declares.
func (op *InlineVariableOperation) localVariable(e *evaluator, name inspector.Cursor) (*localVariable, error) {
	d := &localVariable{evaluator: e, obj: e.info.Defs[name.Node().(*ast.Ident)].(*gotypes.Var), last: true}
	parent := name.Parent()

	switch n := parent.Node().(type) {
	case *ast.AssignStmt:
		if len(n.Lhs) != 1 {
			return nil, op.refuse("it is declared together with other variables")
		}

		d.stmt, d.remove, d.value = parent, n, n.Rhs[0]
	case *ast.ValueSpec:
		if len(n.Names) != 1 {
			return nil, op.refuse("it is declared together with other variables")
		}

		if len(n.Values) == 0 {
			return nil, op.refuse("it is declared with no value")
		}

		group := parent.Parent().Node().(*ast.GenDecl)
		d.stmt, d.remove, d.value, d.typ = parent.Parent().Parent(), n, n.Values[0], n.Type
		d.last = group.Specs[len(group.Specs)-1] == n

		if len(group.Specs) == 1 {
			d.remove = group
		}
	}

	switch d.stmt.ParentEdgeKind() {
	case edge.CommClause_Comm, edge.LabeledStmt_Stmt:
		return nil, op.refuse("its declaration is a select case or has a label")
	}

	for c := range e.root.Preorder((*ast.Ident)(nil)) {
		if e.info.Uses[c.Node().(*ast.Ident)] == d.obj {
			d.uses = append(d.uses, c)
		}
	}

	return d, nil
}

// obstacle explains why the uses cannot have the value in their place, or "".
func (d *localVariable) obstacle() string {
	name := d.obj.Name()
	if len(d.uses) == 0 {
		return "it is not used"
	}

	for _, use := range d.uses {
		why := d.writeOrAliasAt(use)
		if why != "" {
			return fmt.Sprintf("%s %s at line %d", name, why, d.line(use.Node().Pos()))
		}

		why = d.nameObstacle(d.value, use.Node().Pos(), d.obj)
		if why != "" {
			return why
		}
	}

	effects := d.effectsOf(d.value)
	if len(d.uses) > 1 && (effects[runs] || effects[creates]) {
		return fmt.Sprintf("%s is used %d times, and each %s would give a new result", name, len(d.uses), d.text(d.value))
	}

	if !effects[runs] && !effects[reads] && !effects[readsLocal] {
		if effects[creates] && repeats(d.uses[0], d.stmt.Parent()) {
			return fmt.Sprintf("%s is used in a loop or a function literal, and each %s would give a new result", name, d.text(d.value))
		}

		return ""
	}

	next, ok := d.next()
	for _, use := range d.uses {
		if !ok || !within(next.Node(), use.Node().Pos()) {
			return fmt.Sprintf("%s can give something else after the next statement, where line %d uses %s", d.text(d.value), d.line(use.Node().Pos()), name)
		}

		why := d.orderObstacle(d.value, effects, next, use, d.stmt.Node())
		if why != "" {
			return why
		}
	}

	return ""
}

// next returns the code that runs right after the declaration: the next
// statement, or the one whose init statement the declaration is.
func (d *localVariable) next() (inspector.Cursor, bool) {
	switch d.stmt.ParentEdgeKind() {
	case edge.BlockStmt_List, edge.CaseClause_Body, edge.CommClause_Body:
		next, ok := d.stmt.NextSibling()
		return next, ok && d.last
	}

	return d.stmt.Parent(), true
}

// textAt writes the value for use, or explains why it cannot.
func (d *localVariable) textAt(use inspector.Cursor) (text, why string) {
	text = d.text(d.value)
	pos := use.Node().Pos()

	convert, why := d.constantObstacle(use)
	if why != "" {
		return "", why
	}

	own := d.ownType(d.value)

	switch {
	case d.typ != nil && !givesType(own, d.obj.Type()):
		why = d.nameObstacle(d.typ, pos, d.obj)
		if why != "" {
			return "", why
		}

		return conversionTo(d.typ, d.text(d.typ)) + "(" + text + ")", ""
	case convert && own != nil && hasBasicInfo(own, gotypes.IsUntyped):
		typ := d.obj.Type().String()
		if d.lookup(typ, pos) != gotypes.Universe.Lookup(typ) {
			return "", fmt.Sprintf("%s means something else at line %d", typ, d.line(pos))
		}

		return typ + "(" + text + ")", ""
	case needsParens(d.value, use):
		return "(" + text + ")", ""
	}

	return text, ""
}

// givesType reports whether a variable declared with just a value of type own
// gets type typ.
func givesType(own, typ gotypes.Type) bool {
	return own != nil && gotypes.Identical(gotypes.Default(own), typ)
}

// conversionTo spells typ, whose source is text, so an operand can follow it.
func conversionTo(typ ast.Expr, text string) string {
	switch typ.(type) {
	case *ast.StarExpr, *ast.FuncType, *ast.ChanType:
		return "(" + text + ")"
	}

	return text
}

// constantObstacle finds the arithmetic around use that becomes constant with
// a numeric constant in its place. Constants have no width and take the type of
// the other operand, so convert is set when the value must keep the variable's
// type, and why when not even that gives the same result.
func (d *localVariable) constantObstacle(use inspector.Cursor) (convert bool, why string) {
	const inexact = gotypes.IsFloat | gotypes.IsComplex

	if d.info.Types[d.value].Value == nil || !hasBasicInfo(d.obj.Type(), gotypes.IsNumeric) {
		return false, ""
	}

	for c := use; ; c = c.Parent() {
		switch p := c.Parent().Node().(type) {
		case *ast.ParenExpr, *ast.UnaryExpr:
		case *ast.CallExpr:
			if !d.info.Types[p.Fun].IsType() {
				return convert, ""
			}

			convert = convert || hasBasicInfo(d.obj.Type(), inexact)
		case *ast.BinaryExpr:
			if !d.constantAfter(p.X) || !d.constantAfter(p.Y) {
				return convert, ""
			}

			if isComparison(p.Op) {
				return convert || hasBasicInfo(d.obj.Type(), inexact), ""
			}

			if hasBasicInfo(d.info.TypeOf(p), inexact) {
				return false, fmt.Sprintf("%s at line %d would become a constant, which Go computes exactly", d.text(p), d.line(p.Pos()))
			}

			convert = true
		default:
			return convert, ""
		}
	}
}

// constantAfter reports whether expr is constant once the variable is replaced
// by a constant.
func (d *localVariable) constantAfter(expr ast.Expr) bool {
	if d.info.Types[expr].Value != nil {
		return true
	}

	switch x := expr.(type) {
	case *ast.Ident:
		return d.info.Uses[x] == d.obj
	case *ast.ParenExpr:
		return d.constantAfter(x.X)
	case *ast.UnaryExpr:
		return x.Op != token.AND && x.Op != token.ARROW && d.constantAfter(x.X)
	case *ast.BinaryExpr:
		return d.constantAfter(x.X) && d.constantAfter(x.Y)
	case *ast.CallExpr:
		return d.info.Types[x.Fun].IsType() && len(x.Args) == 1 && d.constantAfter(x.Args[0])
	}

	return false
}

// needsParens reports whether value has to be parenthesized in place of use.
func needsParens(value ast.Expr, use inspector.Cursor) bool {
	kind := use.ParentEdgeKind()

	if holdsCompositeLit(value) && inHeader(use) {
		return true
	}

	operand := slices.Contains([]edge.Kind{edge.UnaryExpr_X, edge.StarExpr_X, edge.SelectorExpr_X, edge.IndexExpr_X,
		edge.SliceExpr_X, edge.TypeAssertExpr_X, edge.CallExpr_Fun}, kind)
	inBinary := kind == edge.BinaryExpr_X || kind == edge.BinaryExpr_Y

	switch v := value.(type) {
	case *ast.UnaryExpr, *ast.StarExpr:
		return operand || inBinary
	case *ast.BinaryExpr:
		if !inBinary {
			return operand
		}

		prec, around := v.Op.Precedence(), use.Parent().Node().(*ast.BinaryExpr).Op.Precedence()

		return prec < around || prec == around && kind == edge.BinaryExpr_Y
	}

	return false
}

func holdsCompositeLit(expr ast.Expr) bool {
	found := false

	ast.Inspect(expr, func(n ast.Node) bool {
		_, ok := n.(*ast.CompositeLit)
		found = found || ok

		return !found
	})

	return found
}

// inHeader reports whether c is where the parser takes a brace for the body of
// an if, for or switch.
func inHeader(c inspector.Cursor) bool {
	for ; ; c = c.Parent() {
		switch c.ParentEdgeKind() {
		case edge.CallExpr_Args, edge.ParenExpr_X, edge.CompositeLit_Elts, edge.IndexExpr_Index:
			return false
		case edge.IfStmt_Init, edge.IfStmt_Cond, edge.ForStmt_Init, edge.ForStmt_Cond, edge.ForStmt_Post, edge.RangeStmt_X,
			edge.SwitchStmt_Init, edge.SwitchStmt_Tag, edge.TypeSwitchStmt_Init, edge.TypeSwitchStmt_Assign:
			return true
		}

		_, isStmt := c.Node().(ast.Stmt)
		if isStmt {
			return false
		}
	}
}
