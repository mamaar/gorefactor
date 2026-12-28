package refactor

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/scanner"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// inlinee is a function or method whose calls are replaced by its body.
type inlinee struct {
	*evaluator // of the file that declares it
	decl       *ast.FuncDecl
	body       inspector.Cursor
	params     []inlineParam // the receiver first
	variadic   bool
	only       int // offset of the "(" of the one call to inline, 0 for all
}

type inlineParam struct {
	name string // empty or _ when the body cannot use it
	typ  ast.Expr
	obj  gotypes.Object
	uses []inspector.Cursor
}

// newInlinee describes the function or method sym, which has a body.
func newInlinee(ws *types.Workspace, sym *types.Symbol, parser *analysis.GoParser) (*inlinee, error) {
	e, err := newEvaluator(ws, sym.File, parser)
	if err != nil {
		return nil, err
	}

	for c := range e.root.Preorder((*ast.FuncDecl)(nil)) {
		decl := c.Node().(*ast.FuncDecl)
		if decl.Name.Pos() != sym.Position || decl.Body == nil {
			continue
		}

		body, _ := c.FindNode(decl.Body)
		in := &inlinee{evaluator: e, decl: decl, body: body}

		for _, field := range slices.Concat(listOf(decl.Recv), listOf(decl.Type.Params)) {
			_, in.variadic = field.Type.(*ast.Ellipsis)
			if len(field.Names) == 0 {
				in.params = append(in.params, inlineParam{typ: field.Type})
			}

			for _, name := range field.Names {
				in.params = append(in.params, in.param(name, field.Type))
			}
		}

		return in, nil
	}

	return nil, &types.RefactorError{
		Type:    types.SymbolNotFound,
		Message: fmt.Sprintf("function body not found: %s", sym.Name),
	}
}

func (in *inlinee) param(name *ast.Ident, typ ast.Expr) inlineParam {
	p := inlineParam{name: name.Name, typ: typ, obj: in.info.Defs[name]}

	for c := range in.body.Preorder((*ast.Ident)(nil)) {
		if p.obj != nil && in.info.Uses[c.Node().(*ast.Ident)] == p.obj {
			p.uses = append(p.uses, c)
		}
	}

	return p
}

// isCall reports whether call, in a file with the given type information, calls
// the function by its bare name or the method on a value.
func (in *inlinee) isCall(info *gotypes.Info, call *ast.CallExpr) bool {
	id, ok := call.Fun.(*ast.Ident)
	if in.decl.Recv != nil {
		sel, isSel := call.Fun.(*ast.SelectorExpr)
		if !isSel || info.Selections[sel] == nil || info.Selections[sel].Kind() != gotypes.MethodVal {
			return false
		}

		id, ok = sel.Sel, true
	}

	if !ok {
		return false
	}

	return info.Uses[id] != nil && analysis.ObjectIDOf(info.Uses[id]) == analysis.ObjectIDOf(in.info.Defs[in.decl.Name])
}

// callsIn returns the calls in caller's file.
func (in *inlinee) callsIn(caller *evaluator) []inspector.Cursor {
	var calls []inspector.Cursor

	for c := range caller.root.Preorder((*ast.CallExpr)(nil)) {
		call := c.Node().(*ast.CallExpr)
		if in.isCall(caller.info, call) && (in.only == 0 || caller.ws.FileSet.Position(call.Lparen).Offset == in.only) {
			calls = append(calls, c)
		}
	}

	return calls
}

// goes reports whether the plan inlines call too.
func (c *inlineCall) goes(call *ast.CallExpr) bool {
	return call == c.call || c.only == 0 && c.isCall(c.caller.info, call)
}

// lostComment returns a comment of the call that text does not have, or "".
func lostComment(file *types.File, call *ast.CallExpr, text string) string {
	for _, group := range file.AST.Comments {
		for _, comment := range group.List {
			if call.Pos() <= comment.Pos() && comment.Pos() < call.End() && !strings.Contains(text, comment.Text) {
				return comment.Text
			}
		}
	}

	return ""
}

// inlineIn returns the edits that inline the calls in caller's file. A call
// with another one inside it is left for a next run, with a warning.
func (in *inlinee) inlineIn(caller *evaluator, what string) (changes []types.Change, warnings []string, err error) {
	calls := in.callsIn(caller)
	var imports []neededImport

	for i, at := range calls {
		if i+1 < len(calls) && at.Contains(calls[i+1]) {
			warnings = append(warnings, fmt.Sprintf("%s:%d: %s is left as a call, since it holds another call of %s; run again to inline it",
				relToRoot(caller.ws, caller.file.Path), caller.line(at.Node().Pos()), caller.text(at.Node()), in.decl.Name.Name))

			continue
		}

		c := &inlineCall{inlinee: in, caller: caller, at: at, call: at.Node().(*ast.CallExpr)}

		text, why := c.replacement()
		if why != "" {
			return nil, nil, &types.RefactorError{
				Type: types.InvalidOperation,
				Message: fmt.Sprintf("cannot inline %s at %s:%d: %s",
					in.decl.Name.Name, relToRoot(caller.ws, caller.file.Path), caller.line(at.Node().Pos()), why),
			}
		}

		lost := lostComment(caller.file, c.call, text)
		if lost != "" {
			return nil, nil, &types.RefactorError{
				Type: types.InvalidOperation,
				Message: fmt.Sprintf("cannot inline %s at %s:%d: the comment %s inside the call would be lost",
					in.decl.Name.Name, relToRoot(caller.ws, caller.file.Path), caller.line(at.Node().Pos()), lost),
			}
		}

		start, end := nodeOffsets(caller.ws, at.Node())
		changes = append(changes, types.Change{
			File:        caller.file.Path,
			Start:       start,
			End:         end,
			OldText:     caller.text(at.Node()),
			NewText:     text,
			Description: fmt.Sprintf("Inline %s call %s", what, in.decl.Name.Name),
		})

		for _, imp := range c.imports {
			if !slices.Contains(imports, imp) {
				imports = append(imports, imp)
			}
		}
	}

	if len(imports) > 0 {
		change := generateNeededImportsChange(caller.ws, caller.file, imports)
		if change != nil {
			changes = append(changes, *change)
		}
	}

	return changes, warnings, nil
}

// inlineCall is one call being replaced.
type inlineCall struct {
	*inlinee
	caller  *evaluator
	at      inspector.Cursor
	call    *ast.CallExpr
	args    []inlineArg    // one per parameter, without a variadic one
	extra   []ast.Expr     // what the variadic parameter gets
	imports []neededImport // what the caller's file lacks
}

// inlineArg is what a parameter gets.
type inlineArg struct {
	expr    ast.Expr
	text    string
	operand string       // text where a selector follows, which needs no & or *
	typ     gotypes.Type // of the parameter
	own     gotypes.Type // of expr alone
	effects map[effect]bool
}

// replacement returns the text to put in place of the call, or why there is none.
func (c *inlineCall) replacement() (text, why string) {
	for _, name := range []string{c.caller.unresolved(c.call), c.unresolved(c.decl)} {
		if name != "" {
			return "", fmt.Sprintf("type errors leave %s without a meaning", name)
		}
	}

	if c.variadic && len(c.params[len(c.params)-1].uses) > 0 {
		return "", fmt.Sprintf("its variadic parameter %s is used in the body", c.params[len(c.params)-1].name)
	}

	why = c.nameObstacle(c.decl.Body)
	if why != "" {
		return "", why
	}

	spread := c.bindArgs()
	block := c.decl.Body

	value, isValue := c.returnedValue()

	switch c.at.ParentEdgeKind() {
	case edge.DeferStmt_Call, edge.GoStmt_Call:
		return c.literal(c.text(block))
	}

	why = c.actsOnCaller(c.decl.Body, isValue)
	if why != "" {
		return "", why
	}

	if !isValue {
		return c.statements(spread)
	}

	if !spread && !c.usesResult(value.Node()) && c.keepsOrder(value) && c.keepsOrderAround(value) {
		text, ok := c.inPlace(value)
		if ok {
			return text, ""
		}
	}

	return c.literal("{ return " + c.text(value.Node()) + " }")
}

// returnedValue returns the one expression the body consists of, if it does: a
// value, or a call that gives all the results.
func (c *inlineCall) returnedValue() (inspector.Cursor, bool) {
	if len(c.decl.Body.List) != 1 {
		return inspector.Cursor{}, false
	}

	ret, ok := c.decl.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return inspector.Cursor{}, false
	}

	return c.body.FindNode(ret.Results[0])
}

// bindArgs pairs the parameters with what they get. spread is set when one
// call gives the values of several parameters.
func (c *inlineCall) bindArgs() (spread bool) {
	sig := c.caller.info.TypeOf(c.call.Fun).(*gotypes.Signature)
	given := c.call.Args

	if c.decl.Recv != nil {
		c.args = append(c.args, c.receiverArg(c.call.Fun.(*ast.SelectorExpr)))
	}

	if len(given) == 1 {
		_, spread = c.caller.info.TypeOf(given[0]).(*gotypes.Tuple)
		if spread {
			return true
		}
	}

	for i, expr := range given {
		if c.variadic && i >= sig.Params().Len()-1 {
			c.extra = given[i:]
			break
		}

		text := c.caller.text(expr)
		c.args = append(c.args, inlineArg{
			expr: expr, text: text, operand: text,
			typ: sig.Params().At(i).Type(), own: c.caller.ownType(expr), effects: c.caller.effectsOf(expr),
		})
	}

	return false
}

// receiverArg spells out the embedded fields, the address and the indirection
// that a method call on fun leaves implicit.
func (c *inlineCall) receiverArg(fun *ast.SelectorExpr) inlineArg {
	sel := c.caller.info.Selections[fun]
	index := sel.Index()
	t := sel.Recv()
	effects := c.caller.effectsOf(fun.X)
	operand := c.caller.text(fun.X)
	expr := fun.X

	_, composite := fun.X.(*ast.CompositeLit)
	if composite {
		operand = "(" + operand + ")"
	}

	for _, i := range index[:len(index)-1] {
		ptr, ok := t.Underlying().(*gotypes.Pointer)
		if ok {
			t = ptr.Elem()
			effects[reads] = true
		}

		field := t.Underlying().(*gotypes.Struct).Field(i)
		t = field.Type()
		operand += "." + field.Name()
		expr = &ast.SelectorExpr{X: expr, Sel: ast.NewIdent(field.Name())}
	}

	_, isPointer := t.Underlying().(*gotypes.Pointer)
	typ := sel.Obj().(*gotypes.Func).Signature().Recv().Type()
	_, wantsPointer := typ.Underlying().(*gotypes.Pointer)
	text := operand

	switch {
	case wantsPointer && !isPointer:
		_, isVar := ast.Unparen(expr).(*ast.Ident)
		if isVar {
			clear(effects) // the address of a variable stays the same
		}

		text, expr = "&"+operand, &ast.UnaryExpr{Op: token.AND, X: expr}
	case isPointer && !wantsPointer:
		effects[reads] = true
		text, expr = "*"+operand, &ast.StarExpr{X: expr}
	}

	return inlineArg{expr: expr, text: text, operand: operand, typ: typ, own: typ, effects: effects}
}

// nameObstacle explains which name in n, a part of the declaration, has another
// meaning at the call, or "". It notes the imports that the caller's file lacks.
func (c *inlineCall) nameObstacle(n ast.Node) string {
	why := ""

	inspectIdents(n, func(id *ast.Ident) {
		obj := c.info.Uses[id]
		if why != "" || obj == nil {
			return
		}

		v, isVar := obj.(*gotypes.Var)
		if isVar && (v.IsField() || within(c.decl, v.Pos())) || within(c.decl.Body, obj.Pos()) {
			return
		}

		_, isTypeParam := obj.Type().(*gotypes.TypeParam)
		if isTypeParam {
			why = fmt.Sprintf("the type parameter %s has no name at the call", id.Name)
			return
		}

		found := c.caller.lookup(id.Name, c.call.Pos())
		pkg, isPkg := obj.(*gotypes.PkgName)

		switch {
		case found == nil && isPkg:
			alias := ""
			if pkg.Name() != pkg.Imported().Name() {
				alias = pkg.Name()
			}

			c.imports = append(c.imports, neededImport{alias: alias, path: pkg.Imported().Path()})
		case found == nil:
			why = id.Name + " is not declared there"
		case !sameDeclaration(found, obj):
			why = id.Name + " means something else there"
		}
	})

	return why
}

// keepsOrder reports whether the arguments can be evaluated where value, an
// expression of the body, uses the parameters instead of before it.
//
// Ceiling: an argument that would panic does not when value leaves it out.
func (c *inlineCall) keepsOrder(value inspector.Cursor) bool {
	running, reading := 0, 0
	last := token.NoPos

	for _, expr := range c.extra {
		if c.caller.effectsOf(expr)[runs] {
			return false
		}
	}

	for i, arg := range c.args {
		uses := c.params[i].uses

		for _, use := range uses {
			if !c.standsFor(arg, use) || len(arg.effects) > 0 && repeats(use, value) {
				return false
			}
		}

		if arg.effects[creates] && len(uses) > 1 || arg.effects[runs] && len(uses) != 1 {
			return false
		}

		switch {
		case arg.effects[runs]:
			running++

			if uses[0].Node().Pos() < last || evaluatedLater(uses[0], value) {
				return false
			}

			last = uses[0].Node().Pos()
		case arg.effects[reads]:
			reading++
		default:
			continue
		}

		conflict := false

		c.visitEffects(value.Node(), func(ast.Node) bool { return false }, func(n ast.Node, eff effect) {
			for _, use := range uses {
				holds := within(n, use.Node().Pos())
				conflict = conflict || !holds && (eff == runs || eff == reads && arg.effects[runs])
			}
		})

		if conflict {
			return false
		}
	}

	return running == 0 || reading == 0
}

// standsFor reports whether arg can be written at use: the body does not change
// the parameter there, and gives no other meaning to the names in arg.
func (c *inlineCall) standsFor(arg inlineArg, use inspector.Cursor) bool {
	if c.writeOrAliasAt(use) != "" {
		return false
	}

	captured := false

	inspectIdents(arg.expr, func(id *ast.Ident) {
		if c.caller.info.Uses[id] == nil {
			return
		}

		found := c.lookup(id.Name, use.Node().Pos())
		captured = captured || found != nil && within(c.decl.Body, found.Pos())
	})

	return !captured
}

// evaluatedLater reports whether outer evaluates c later than its first part,
// not at all, or more than once.
func evaluatedLater(c, outer inspector.Cursor) bool {
	for ; c != outer; c = c.Parent() {
		if conditional(c) {
			return true
		}
	}

	return false
}

// keepsOrderAround reports whether value gives the same when the statement
// around the call evaluates it along with its other operands: Go orders calls,
// but not a read and a call.
func (c *inlineCall) keepsOrderAround(value inspector.Cursor) bool {
	late := false
	inner := false

	isRun := func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return false
		}

		eff, ok := c.callEffect(call)

		return ok && eff == runs
	}

	// The operands of a call are read before it.
	c.visitEffects(value.Node(), func(n ast.Node) bool {
		run := isRun(n)
		inner = inner || run

		return run
	}, func(_ ast.Node, eff effect) { late = late || eff == reads })

	for i, arg := range c.args {
		late = late || arg.effects[reads] && len(c.params[i].uses) > 0 && !inner
	}

	if !late {
		return true
	}

	outer := c.at
	for !isStmtOrDecl(outer.Node()) {
		outer = outer.Parent()
	}

	holds := func(n ast.Node) bool { return within(n, c.call.Pos()) && c.call.End() <= n.End() }
	kept := true

	c.caller.visitEffects(outer.Node(), func(n ast.Node) bool {
		_, isStmt := n.(ast.Stmt)
		return n == c.call || isStmt && !holds(n)
	}, func(n ast.Node, eff effect) {
		call, ok := n.(*ast.CallExpr)
		inlined := ok && !inner && c.goes(call)

		if eff == runs && !holds(n) && !inlined {
			kept = false
		}
	})

	return kept
}

// inPlace writes value with the arguments in it as an operand at the call. ok
// is false when a constant or a type cannot be kept that way.
func (c *inlineCall) inPlace(value inspector.Cursor) (text string, ok bool) {
	texts, failed := c.useTexts(nil)
	if failed >= 0 {
		return "", false
	}

	expr := value.Node().(ast.Expr)
	text = c.substituted(expr, texts)

	if c.at.ParentEdgeKind() == edge.ExprStmt_X {
		return c.discarding(expr) + text, !c.info.Types[expr].IsNil()
	}

	results, several := c.info.TypeOf(expr).(*gotypes.Tuple)
	if several {
		return text, gotypes.Identical(results, c.info.Defs[c.decl.Name].(*gotypes.Func).Signature().Results())
	}

	field := c.decl.Type.Results.List[0]
	typ := c.caller.info.TypeOf(c.call)
	convert := !givesType(c.ownType(expr), c.info.TypeOf(field.Type)) && !convertsTo(c.caller.info, c.at, typ) || c.shiftsUntyped(expr)

	if c.constantAfter(expr, c.constantUse) {
		around := func(text string) func(ast.Node) string {
			return func(n ast.Node) string { return c.caller.replacing(n, c.call, text) }
		}

		outermost, fixed, why := c.caller.constantAround(c.at, typ, func(e ast.Expr) bool {
			call, ok := e.(*ast.CallExpr)
			return ok && c.goes(call)
		})
		if why != "" {
			return "", false
		}

		if fixed && !convert {
			name, why := c.typeText(field.Type, typ)
			if why != "" {
				return "", false
			}

			convert, ok = c.needsType(outermost, around("("+text+")"), around(name+"("+text+")"))
			if !ok {
				return "", false
			}
		}
	}

	if convert {
		name, why := c.typeText(field.Type, typ)
		return name + "(" + text + ")", why == ""
	}

	inBraces := inHeader(c.at) && slices.ContainsFunc(c.args, func(a inlineArg) bool { return holdsCompositeLit(a.expr) })
	if inBraces || needsParens(expr, c.at) {
		return "(" + text + ")", true
	}

	return text, true
}

// discarding returns what has to precede value for it to be a statement.
func (c *inlineCall) discarding(value ast.Expr) string {
	call, isCall := ast.Unparen(value).(*ast.CallExpr)
	if isCall {
		eff, ok := c.callEffect(call)
		if ok && eff == runs {
			return ""
		}
	}

	return "_ = "
}

// constantUse reports whether expr is a parameter that gets a constant.
func (c *inlineCall) constantUse(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	if !ok {
		return false
	}

	for i, arg := range c.args {
		if c.params[i].obj != nil && c.info.Uses[id] == c.params[i].obj {
			return c.caller.info.Types[arg.expr].Value != nil
		}
	}

	return false
}

// needsType reports whether a constant must keep its type in the operation
// outermost, written by plain without the type and by typed with it. ok is
// false when the typed operation is not valid, as when it overflows.
func (c *inlineCall) needsType(outermost *ast.BinaryExpr, plain, typed func(ast.Node) string) (needed, ok bool) {
	if outermost == nil {
		return true, true
	}

	want, err := gotypes.Eval(c.ws.FileSet, c.caller.typesPkg, c.call.Pos(), typed(outermost))
	if err != nil {
		return false, false
	}

	got, err := gotypes.Eval(c.ws.FileSet, c.caller.typesPkg, c.call.Pos(), plain(outermost))
	if err != nil || got.Value == nil || want.Value == nil {
		return true, true
	}

	return !gotypes.Identical(gotypes.Default(got.Type), want.Type) || !constant.Compare(got.Value, token.EQL, want.Value), true
}

// useTexts writes the arguments for the uses of the parameters, but for those in
// bound. failed is a parameter whose argument cannot be written there, or -1.
func (c *inlineCall) useTexts(bound map[int]bool) (texts map[ast.Node]string, failed int) {
	texts = make(map[ast.Node]string)
	typed := make(map[ast.Node]string) // with the type of every constant in arithmetic
	operations := make(map[*ast.BinaryExpr]int)

	for i, arg := range c.args {
		if bound[i] {
			continue
		}

		for _, use := range c.params[i].uses {
			text, withType, outermost, ok := c.textAt(i, arg, use)
			if !ok {
				return nil, i
			}

			texts[use.Node()], typed[use.Node()] = text, withType
			if outermost != nil && text != withType {
				operations[outermost] = i
			}
		}
	}

	keepTypes := false
	failed = -1

	for op, i := range operations {
		needed, ok := c.needsType(op,
			func(n ast.Node) string { return c.substituted(n, texts) },
			func(n ast.Node) string { return c.substituted(n, typed) })
		if !ok {
			failed = max(failed, i)
		}

		keepTypes = keepTypes || needed
	}

	if keepTypes {
		return typed, failed
	}

	return texts, failed
}

// textAt writes arg, which parameter i gets, at use. typed is the same with the
// parameter's type when use is an operand of outermost, which becomes constant.
func (c *inlineCall) textAt(i int, arg inlineArg, use inspector.Cursor) (text, typed string, outermost *ast.BinaryExpr, ok bool) {
	convert, keep := !givesType(arg.own, arg.typ) && !convertsTo(c.info, use, c.params[i].obj.Type()), false

	if c.caller.info.Types[arg.expr].Value != nil {
		var why string

		outermost, keep, why = c.constantAround(use, arg.typ, c.constantUse)
		if why != "" {
			return "", "", nil, false
		}
	}

	text = arg.text

	switch {
	case use.ParentEdgeKind() == edge.SelectorExpr_X && arg.operand != arg.text:
		text = arg.operand
	case needsParens(arg.expr, use):
		text = "(" + text + ")"
	}

	if !convert && !keep {
		return text, text, outermost, true
	}

	name, why := c.typeText(c.params[i].typ, arg.typ)
	if why != "" {
		return "", "", nil, false
	}

	typed = name + "(" + arg.text + ")"
	if convert || outermost == nil {
		text = typed
	}

	return text, typed, outermost, true
}

// typeText spells the type expr of the declaration at the call, where it is
// typ, so an operand can follow it.
func (c *inlineCall) typeText(expr ast.Expr, typ gotypes.Type) (text, why string) {
	basic, ok := typ.(*gotypes.Basic)
	if ok && c.caller.lookup(basic.Name(), c.call.Pos()) == gotypes.Universe.Lookup(basic.Name()) {
		return basic.Name(), ""
	}

	why = c.nameObstacle(expr)

	return conversionTo(expr, c.text(expr)), why
}

// convertsTo reports whether the expression at c is passed to a parameter of
// type typ, which converts it.
func convertsTo(info *gotypes.Info, c inspector.Cursor, typ gotypes.Type) bool {
	if c.ParentEdgeKind() != edge.CallExpr_Args {
		return false
	}

	param := paramTypeOf(info, c)

	return param != nil && gotypes.Identical(param, typ) && !infersFrom(info, c, param)
}

// infersFrom reports whether the argument at arg, whose parameter has the type
// param at this call, decides a type argument of a generic function.
func infersFrom(info *gotypes.Info, arg inspector.Cursor, param gotypes.Type) bool {
	_, i := arg.ParentEdge()
	call := arg.Parent().Node().(*ast.CallExpr)

	fn, ok := typeutil.Callee(info, call).(*gotypes.Func)
	if !ok {
		return false
	}

	sig := fn.Origin().Signature()
	explicit := 0

	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.IndexExpr:
		explicit = 1
	case *ast.IndexListExpr:
		explicit = len(fun.Indices)
	}

	if explicit >= sig.TypeParams().Len() {
		return false
	}

	generic := sig.Params().At(min(i, sig.Params().Len()-1)).Type()

	slice, ok := generic.(*gotypes.Slice)
	if ok && sig.Variadic() && i >= sig.Params().Len()-1 {
		generic = slice.Elem()
	}

	// One without a type parameter is the same at every call.
	return !gotypes.Identical(generic, param)
}

// paramTypeOf returns the type of the parameter that gets the argument at arg,
// or nil for a builtin, a conversion or a slice spread over a variadic one.
func paramTypeOf(info *gotypes.Info, arg inspector.Cursor) gotypes.Type {
	_, i := arg.ParentEdge()
	call := arg.Parent().Node().(*ast.CallExpr)

	sig, ok := info.TypeOf(call.Fun).(*gotypes.Signature)
	if !ok || info.Types[call.Fun].IsBuiltin() {
		return nil
	}

	last := sig.Params().Len() - 1
	if !sig.Variadic() || i < last {
		return sig.Params().At(i).Type()
	}

	slice, ok := sig.Params().At(last).Type().(*gotypes.Slice)
	if !ok || call.Ellipsis.IsValid() {
		return nil
	}

	return slice.Elem()
}

// statements writes the body as statements in place of the call. An argument
// that cannot be written where the body uses it is bound to a name of its own.
func (c *inlineCall) statements(spread bool) (text, why string) {
	switch {
	case spread:
		return "", "one call gives several of its arguments"
	case c.usesResult(c.decl.Body):
		return "", "its body uses a named result"
	case !c.hasRoom():
		return "", "there is room for one statement only"
	}

	texts, bound := c.bodyTexts()
	taken := c.text(c.decl.Body) + c.caller.text(c.call)
	var binds []string

	for i, arg := range c.args {
		p := c.params[i]

		switch {
		case len(p.uses) == 0:
			if arg.effects[runs] {
				binds = append(binds, "_ = "+arg.text)
			}

			continue
		case !bound[i]:
			continue
		}

		temp := p.name + "_"
		for strings.Contains(taken, temp) {
			temp += "_"
		}

		taken += " " + temp

		for _, use := range p.uses {
			texts[use.Node()] = temp
		}

		bind := temp + " := " + arg.text
		if !givesType(arg.own, arg.typ) {
			typ, why := c.typeText(p.typ, arg.typ)
			if why != "" {
				return "", why
			}

			bind = "var " + temp + " " + typ + " = " + arg.text
		}

		binds = append(binds, bind)

		// Unlike a parameter, a variable has to be read.
		if !slices.ContainsFunc(p.uses, func(use inspector.Cursor) bool { return use.ParentEdgeKind() != edge.AssignStmt_Lhs }) {
			binds = append(binds, "_ = "+temp)
		}
	}

	for _, expr := range c.extra {
		if c.caller.effectsOf(expr)[runs] {
			binds = append(binds, "_ = "+c.caller.text(expr))
		}
	}

	if len(c.decl.Body.List) > 0 {
		text = c.substituted(c.decl.Body, texts)
		text = strings.TrimSpace(text[1 : len(text)-1])
	}

	if len(binds) == 0 && !declares(c.decl.Body) {
		return text + lineBreakAfterComment(text), ""
	}

	return "{\n" + strings.Join(append(binds, text), "\n") + "\n}", ""
}

// bodyTexts writes the arguments for the uses of the parameters in a body of
// statements, but for those in bound, which have to be evaluated before it.
func (c *inlineCall) bodyTexts() (texts map[ast.Node]string, bound map[int]bool) {
	bound = make(map[int]bool)

	if c.keepsOrderInStatement() {
		texts, failed := c.useTexts(bound)
		if failed < 0 {
			return texts, bound
		}
	}

	for i, arg := range c.args {
		bound[i] = len(c.params[i].uses) > 0 && !c.lasts(arg, c.params[i])
	}

	for {
		texts, failed := c.useTexts(bound)
		if failed < 0 {
			return texts, bound
		}

		bound[failed] = true
	}
}

// keepsOrderInStatement reports whether the body is one call that can evaluate
// the arguments itself.
func (c *inlineCall) keepsOrderInStatement() bool {
	if len(c.decl.Body.List) != 1 {
		return false
	}

	stmt, ok := c.decl.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}

	value, ok := c.body.FindNode(stmt.X)

	return ok && c.keepsOrder(value)
}

// lasts reports whether arg gives the same all through the body and can be
// written at every use of p.
func (c *inlineCall) lasts(arg inlineArg, p inlineParam) bool {
	if arg.effects[runs] || arg.effects[reads] || arg.effects[creates] {
		return false
	}

	return !slices.ContainsFunc(p.uses, func(use inspector.Cursor) bool {
		return !c.standsFor(arg, use) || arg.effects[readsLocal] && repeats(use, c.body)
	})
}

// actsOnCaller explains which part of block would return from, defer to, or
// recover in the caller, or "". isValue is set when block only returns a value.
func (c *inlineCall) actsOnCaller(block *ast.BlockStmt, isValue bool) string {
	why := ""

	ast.Inspect(block, func(n ast.Node) bool {
		what := ""

		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if !isValue {
				what = "return"
			}
		case *ast.DeferStmt:
			what = "defer"
		case *ast.LabeledStmt:
			what = "label"
		case *ast.CallExpr:
			id, ok := ast.Unparen(n.Fun).(*ast.Ident)
			if ok && c.info.Uses[id] == gotypes.Universe.Lookup("recover") {
				what = "recover"
			}
		}

		if why == "" && what != "" {
			why = fmt.Sprintf("the %s at %s:%d would act on the caller", what, relToRoot(c.ws, c.file.Path), c.line(n.Pos()))
		}

		return why == ""
	})

	return why
}

// usesResult reports whether n uses a named result.
func (c *inlineCall) usesResult(n ast.Node) bool {
	found := false

	inspectIdents(n, func(id *ast.Ident) {
		obj := c.info.Uses[id]
		found = found || obj != nil && c.decl.Type.Results != nil && within(c.decl.Type.Results, obj.Pos())
	})

	return found
}

// shiftsUntyped reports whether expr shifts an untyped constant by a variable,
// which then takes its type from the code around expr.
func (c *inlineCall) shiftsUntyped(expr ast.Expr) bool {
	found := false

	ast.Inspect(expr, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr, *ast.IndexExpr, *ast.FuncLit:
			return false
		case *ast.BinaryExpr:
			if (n.Op != token.SHL && n.Op != token.SHR) || c.info.Types[n].Value != nil || c.info.Types[n.X].Value == nil {
				break
			}

			own := c.ownType(n.X)
			found = found || own != nil && hasBasicInfo(own, gotypes.IsUntyped)
		}

		return !found
	})

	return found
}

// hasRoom reports whether the call is a statement among others.
func (c *inlineCall) hasRoom() bool {
	return c.at.ParentEdgeKind() == edge.ExprStmt_X && inStmtList(c.at.Parent())
}

// declares reports whether block declares names of its own.
func declares(block *ast.BlockStmt) bool {
	return slices.ContainsFunc(block.List, func(s ast.Stmt) bool {
		_, isDecl := s.(*ast.DeclStmt)
		assign, isAssign := s.(*ast.AssignStmt)

		return isDecl || isAssign && assign.Tok == token.DEFINE
	})
}

// literal writes a call of a function literal with the given body, which binds
// the arguments as the call does.
func (c *inlineCall) literal(body string) (text, why string) {
	var params []string

	for _, p := range c.params {
		why = c.nameObstacle(p.typ)
		if why != "" {
			return "", why
		}

		name := p.name
		if name == "" {
			name = "_"
		}

		params = append(params, name+" "+c.text(p.typ))
	}

	results := ""

	if c.decl.Type.Results != nil {
		why = c.nameObstacle(c.decl.Type.Results)
		results = c.text(c.decl.Type.Results) + " "
	}

	start, _ := nodeOffsets(c.ws, c.call)
	open := c.ws.FileSet.Position(c.call.Lparen).Offset - start + 1
	args := c.caller.text(c.call)[open:]

	if c.decl.Recv != nil {
		sep := ""
		if len(c.call.Args) > 0 {
			sep = ", "
		}

		args = c.args[0].text + sep + args
	}

	return "func(" + strings.Join(params, ", ") + ") " + results + body + "(" + args, why
}

// substituted returns the source of n, a part of the body, with texts in place
// of the nodes they are for.
func (c *inlineCall) substituted(n ast.Node, texts map[ast.Node]string) string {
	base, _ := nodeOffsets(c.ws, n)
	src := c.text(n)

	var nodes []ast.Node

	for use := range texts {
		if within(n, use.Pos()) {
			nodes = append(nodes, use)
		}
	}

	slices.SortFunc(nodes, func(a, b ast.Node) int { return int(b.Pos() - a.Pos()) })

	for _, use := range nodes {
		start, end := nodeOffsets(c.ws, use)
		src = src[:start-base] + texts[use] + src[end-base:]
	}

	return src
}

// replacing returns the source of n with text in place of part, which it holds.
func (e *evaluator) replacing(n, part ast.Node, text string) string {
	base, _ := nodeOffsets(e.ws, n)
	start, end := nodeOffsets(e.ws, part)
	src := e.text(n)

	return src[:start-base] + text + src[end-base:]
}

// lineBreakAfterComment returns "\n" when text ends in a line comment, which
// would otherwise swallow the code that follows it on the caller's line.
func lineBreakAfterComment(text string) string {
	var sc scanner.Scanner

	file := token.NewFileSet().AddFile("", -1, len(text))
	sc.Init(file, []byte(text), nil, scanner.ScanComments)

	endsInComment := false

	for {
		_, tok, lit := sc.Scan()

		switch {
		case tok == token.EOF:
			if endsInComment {
				return "\n"
			}

			return ""
		case tok == token.COMMENT:
			endsInComment = strings.HasPrefix(lit, "//")
		case tok == token.SEMICOLON && lit == "\n":
		default:
			endsInComment = false
		}
	}
}

// inspectIdents calls visit for each identifier in expr other than the
// selected name of a selector, which is not a use of any variable.
func inspectIdents(expr ast.Node, visit func(*ast.Ident)) {
	ast.Inspect(expr, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			inspectIdents(n.X, visit)
			return false
		case *ast.Ident:
			visit(n)
		}

		return true
	})
}
