package refactor

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"go/version"
	"slices"

	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/go/ast/inspector"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/analyzers/srctext"
	"github.com/mamaar/gorefactor/pkg/analyzers/stmtfacts"
	"github.com/mamaar/gorefactor/pkg/types"
)

// evaluator judges whether an expression of a file gives the same when it is
// evaluated at another place of the file.
type evaluator struct {
	ws       *types.Workspace
	file     *types.File
	pkg      *types.Package
	typesPkg *gotypes.Package
	info     *gotypes.Info
	root     inspector.Cursor
	// sharedLoopVars is set when all iterations of a range share its variables.
	sharedLoopVars bool
}

func newEvaluator(ws *types.Workspace, path string, parser *analysis.GoParser) (*evaluator, error) {
	file, pkg, err := ws.FindFile(path)
	if errors.Is(err, types.ErrFileNotFound) {
		return nil, &types.RefactorError{
			Type:    types.FileSystemError,
			Message: fmt.Sprintf("source file not found: %s", path),
		}
	}

	if err != nil {
		return nil, fmt.Errorf("find source file: %w", err)
	}

	if parser != nil {
		parser.EnsureTypeChecked(ws, pkg)
	}

	if pkg.TypesInfo == nil || pkg.TypesPkg == nil {
		return nil, &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: fmt.Sprintf("package %s has no type information", pkg.ImportPath),
		}
	}

	typesPkg, info := typesPkgOf(pkg, file), pkg.TypesInfo
	if typesPkg == pkg.ExternalTestTypesPkg && pkg.ExternalTestTypesInfo != nil {
		info = pkg.ExternalTestTypesInfo
	}

	goVersion := analysis.PackageGoVersion(ws, pkg.Dir)

	return &evaluator{
		ws:             ws,
		file:           file,
		pkg:            pkg,
		typesPkg:       typesPkg,
		info:           info,
		root:           inspector.New([]*ast.File{file.AST}).Root(),
		sharedLoopVars: goVersion != "" && version.Compare(goVersion, "go1.22") < 0,
	}, nil
}

func (e *evaluator) line(pos token.Pos) int { return e.ws.FileSet.Position(pos).Line }

func (e *evaluator) text(n ast.Node) string {
	return srctext.NodeText(e.ws.FileSet, e.file.OriginalContent, n)
}

// effect is what makes the result of an expression depend on when, or how
// often, it is evaluated.
type effect int

const (
	reads      effect = iota // a value that a call may change, or a check that may panic
	readsLocal               // a variable that is assigned again, but not by a call
	creates                  // storage of its own for each evaluation
	runs                     // a call or a channel receive
)

// effectsOf returns the effects of evaluating expr, each once.
func (e *evaluator) effectsOf(expr ast.Expr) map[effect]bool {
	found := make(map[effect]bool)

	e.visitEffects(expr, func(ast.Node) bool { return false }, func(_ ast.Node, eff effect) { found[eff] = true })

	return found
}

// visitEffects reports the effects of evaluating n, leaving out the nodes skip
// holds for and the bodies of function literals.
func (e *evaluator) visitEffects(n ast.Node, skip func(ast.Node) bool, report func(ast.Node, effect)) {
	ast.Inspect(n, func(n ast.Node) bool {
		if n == nil || skip(n) {
			return false
		}

		expr, ok := n.(ast.Expr)
		if ok && (e.info.Types[expr].IsType() || e.info.Types[expr].Value != nil) {
			return false
		}

		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			eff, ok := e.callEffect(n)
			if ok {
				report(n, eff)
			}
		case *ast.UnaryExpr:
			switch n.Op {
			case token.ARROW:
				report(n, runs)
			case token.AND:
				switch ast.Unparen(n.X).(type) {
				case *ast.CompositeLit:
					report(n, creates)
				case *ast.Ident:
					return false // the address of a variable stays the same
				}
			}
		case *ast.CompositeLit:
			switch e.info.TypeOf(n).Underlying().(type) {
			case *gotypes.Slice, *gotypes.Map:
				report(n, creates)
			}
		case *ast.StarExpr, *ast.SliceExpr, *ast.TypeAssertExpr:
			report(n, reads)
		case *ast.IndexExpr:
			_, generic := e.info.TypeOf(n.X).Underlying().(*gotypes.Signature)
			if !generic {
				report(n, reads)
			}
		case *ast.BinaryExpr:
			if e.binaryMayPanic(n) {
				report(n, reads)
			}
		case *ast.SelectorExpr:
			sel := e.info.Selections[n]
			if sel != nil {
				if dereferences(sel) {
					report(n, reads)
				}

				break
			}

			_, isVar := e.info.Uses[n.Sel].(*gotypes.Var)
			if isVar {
				report(n, reads)
			}

			return false // a qualified name
		case *ast.Ident:
			v, isVar := e.info.Uses[n].(*gotypes.Var)
			if !isVar || v.IsField() {
				break
			}

			switch {
			case v.Parent() == v.Pkg().Scope():
				report(n, reads)
			case !e.changes(v):
			case stmtfacts.Captures(e.info, e.file.AST, v):
				report(n, reads)
			default:
				report(n, readsLocal)
			}
		}

		return true
	})
}

// binaryMayPanic reports whether n divides or shifts by a value that may not
// be allowed, or compares what may hold values that cannot be compared.
func (e *evaluator) binaryMayPanic(n *ast.BinaryExpr) bool {
	switch n.Op {
	case token.QUO, token.REM:
		return e.info.Types[n.Y].Value == nil && hasBasicInfo(e.info.TypeOf(n), gotypes.IsInteger)
	case token.SHL, token.SHR:
		return e.info.Types[n.Y].Value == nil && !hasBasicInfo(e.info.TypeOf(n.Y), gotypes.IsUnsigned)
	case token.EQL, token.NEQ:
		// Comparing with an operand that is no interface, nil too, cannot panic.
		return holdsInterface(e.info.TypeOf(n.X)) && holdsInterface(e.info.TypeOf(n.Y))
	}

	return false
}

// holdsInterface reports whether comparing values of type t compares
// interfaces, or may for a type parameter.
func holdsInterface(t gotypes.Type) bool {
	switch u := t.Underlying().(type) {
	case *gotypes.Interface:
		return true
	case *gotypes.Array:
		return holdsInterface(u.Elem())
	case *gotypes.Struct:
		for f := range u.Fields() {
			if holdsInterface(f.Type()) {
				return true
			}
		}
	}

	return false
}

// dereferences reports whether evaluating sel reads through a pointer.
func dereferences(sel *gotypes.Selection) bool {
	fn, isMethod := sel.Obj().(*gotypes.Func)
	if !isMethod || len(sel.Index()) > 1 {
		return sel.Indirect()
	}

	// Indirect is also true for a pointer method called on a pointer.
	_, onPointer := sel.Recv().Underlying().(*gotypes.Pointer)
	_, takesPointer := fn.Signature().Recv().Type().(*gotypes.Pointer)

	return onPointer && !takesPointer
}

// callEffect returns the effect of call itself, without its operands. ok is
// false when it has none.
func (e *evaluator) callEffect(call *ast.CallExpr) (eff effect, ok bool) {
	fun := e.info.Types[call.Fun]

	if fun.IsType() {
		_, slice := fun.Type.Underlying().(*gotypes.Slice)
		if slice {
			return creates, true
		}

		// string(b) and [2]int(b) read the elements of b.
		switch gotypes.Unalias(e.info.TypeOf(call.Args[0])).Underlying().(type) {
		case *gotypes.Slice, *gotypes.Interface:
			// The underlying type of a type parameter is its constraint,
			// which is an interface that boxes nothing.
			_, param := gotypes.Unalias(fun.Type).(*gotypes.TypeParam)

			return reads, param || !gotypes.IsInterface(fun.Type)
		}

		return creates, false
	}

	id, _ := ast.Unparen(call.Fun).(*ast.Ident)
	if !fun.IsBuiltin() || id == nil {
		return runs, true
	}

	switch id.Name {
	case "min", "max", "real", "imag", "complex":
		return reads, false
	case "len", "cap":
		switch e.info.TypeOf(call.Args[0]).Underlying().(type) {
		case *gotypes.Slice, *gotypes.Array, *gotypes.Basic:
			return reads, false
		}

		return reads, true
	case "new", "make":
		return creates, true
	}

	return runs, true
}

// changes reports whether the local variable v may get another value after its
// declaration.
func (e *evaluator) changes(v *gotypes.Var) bool {
	for c := range e.root.Preorder((*ast.Ident)(nil)) {
		id := c.Node().(*ast.Ident)

		switch {
		case e.info.Defs[id] == v:
			kind := c.ParentEdgeKind()
			if e.sharedLoopVars && (kind == edge.RangeStmt_Key || kind == edge.RangeStmt_Value) {
				return true
			}
		case e.info.Uses[id] == v && e.writeOrAliasAt(c) != "":
			return true
		}
	}

	return false
}

// writeOrAliasAt explains why the expression at c is not only read, see
// writeOrAlias.
func (e *evaluator) writeOrAliasAt(c inspector.Cursor) string {
	_, pointer := e.info.TypeOf(c.Node().(ast.Expr)).Underlying().(*gotypes.Pointer)
	if pointer && reachesThrough(c) {
		return "" // what it points to is shared with a copy
	}

	outer := slices.Collect(func(yield func(ast.Node) bool) {
		for p := c.Parent(); p.Node() != nil; p = p.Parent() {
			if !yield(p.Node()) {
				return
			}
		}
	})
	slices.Reverse(outer)

	return writeOrAlias(outer, c.Node().(ast.Expr), e.info)
}

// reachesThrough reports whether the expression at c is the operand of a
// selector, index or slice expression.
func reachesThrough(c inspector.Cursor) bool {
	for c.ParentEdgeKind() == edge.ParenExpr_X {
		c = c.Parent()
	}

	switch c.ParentEdgeKind() {
	case edge.SelectorExpr_X, edge.IndexExpr_X, edge.SliceExpr_X:
		return true
	}

	return false
}

// orderObstacle explains why value, which has the given effects, may give
// something else just before stmt than at at, inside stmt. It returns "" when
// it cannot. decl is a part of stmt that counts as before it, or nil.
//
// Ceiling: in a.b.f(value) the call in value is taken not to assign a.b.
func (e *evaluator) orderObstacle(value ast.Expr, effects map[effect]bool, stmt, at inspector.Cursor, decl ast.Node) string {
	for c := at; c != stmt; c = c.Parent() {
		if conditional(c) {
			return fmt.Sprintf("%s is not evaluated exactly once at line %d", e.text(value), e.line(at.Node().Pos()))
		}

		init := initBefore(c)
		if init != nil && init != decl {
			return fmt.Sprintf("%s runs before line %d uses %s", e.text(init), e.line(at.Node().Pos()), e.text(value))
		}
	}

	pos, end := at.Node().Pos(), at.Node().End()
	holds := func(n ast.Node) bool { return n != nil && n.Pos() <= pos && end <= n.End() }

	// What runs after at whatever the order of operands, the targets of an
	// assignment, which are not read, and the function at is an argument of.
	later := make(map[ast.Node]bool)
	targets := make(map[ast.Node]bool)
	var called []ast.Node

	skip := func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BlockStmt:
			return true
		case *ast.IfStmt:
			later[n.Else] = true
			later[n.Cond] = n.Init != nil && holds(n.Init)
		case *ast.SwitchStmt:
			later[n.Tag] = n.Init != nil && holds(n.Init)
		case *ast.ForStmt:
			later[n.Cond], later[n.Post] = true, true
		case *ast.RangeStmt:
			later[n.Key], later[n.Value] = true, true
		case *ast.CallExpr:
			if holds(n) && !holds(n.Fun) {
				called = append(called, n.Fun)
			}
		case *ast.AssignStmt:
			for _, l := range n.Lhs {
				targets[ast.Unparen(l)] = n.Tok == token.ASSIGN
			}
		}

		return n == decl || n == at.Node() || later[n]
	}

	inCalled := func(n ast.Node) bool {
		return slices.ContainsFunc(called, func(fun ast.Node) bool { return within(fun, n.Pos()) })
	}

	// The operands of a call are read before it, so only other reads can move past a later call.
	readsLate := false
	inCall := func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return false
		}

		eff, ok := e.callEffect(call)

		return ok && eff == runs
	}

	e.visitEffects(value, inCall, func(_ ast.Node, eff effect) { readsLate = readsLate || eff == reads })

	why := ""

	e.visitEffects(stmt.Node(), skip, func(n ast.Node, eff effect) {
		conflict := eff == runs && (readsLate || effects[runs] && n.End() <= pos) ||
			eff == reads && effects[runs] && !inCalled(n)

		if why == "" && conflict && !holds(n) && !targets[n] {
			why = fmt.Sprintf("the order of %s and %s at line %d would change", e.text(value), e.text(n), e.line(n.Pos()))
		}
	})

	return why
}

// conditional reports whether the parent of c evaluates it later than its
// first part, not at all, or more than once.
func conditional(c inspector.Cursor) bool {
	switch c.ParentEdgeKind() {
	case edge.BlockStmt_List, edge.CaseClause_List, edge.CaseClause_Body, edge.CommClause_Comm, edge.CommClause_Body,
		edge.IfStmt_Else, edge.ForStmt_Cond, edge.ForStmt_Post, edge.RangeStmt_Key, edge.RangeStmt_Value, edge.LabeledStmt_Stmt:
		return true
	case edge.BinaryExpr_Y:
		op := c.Parent().Node().(*ast.BinaryExpr).Op
		return op == token.LAND || op == token.LOR
	}

	return false
}

// initBefore returns the init statement that assigns, rather than declares,
// before the parent of c evaluates it, or nil.
func initBefore(c inspector.Cursor) ast.Node {
	var init ast.Stmt

	switch p := c.Parent().Node().(type) {
	case *ast.IfStmt:
		init = p.Init
	case *ast.SwitchStmt:
		init = p.Init
	case *ast.TypeSwitchStmt:
		init = p.Init
	}

	assign, ok := init.(*ast.AssignStmt)
	if init == nil || init == c.Node() || ok && assign.Tok == token.DEFINE {
		return nil
	}

	return init
}

// repeats reports whether c can be evaluated more than once for each time
// outer, around it, is.
func repeats(c, outer inspector.Cursor) bool {
	for ; c != outer; c = c.Parent() {
		switch c.ParentEdgeKind() {
		case edge.ForStmt_Cond, edge.ForStmt_Post, edge.ForStmt_Body, edge.RangeStmt_Body, edge.FuncLit_Body:
			return true
		}
	}

	return false
}

// nameObstacle explains which name in n has another meaning at pos, or "".
// removed is a variable whose declaration goes away, or nil.
func (e *evaluator) nameObstacle(n ast.Node, pos token.Pos, removed *gotypes.Var) string {
	why := ""

	inspectIdents(n, func(id *ast.Ident) {
		obj := e.info.Uses[id]
		if why != "" || obj == nil || n.Pos() <= obj.Pos() && obj.Pos() < n.End() {
			return
		}

		v, isVar := obj.(*gotypes.Var)
		if isVar && v.IsField() {
			return
		}

		found := e.lookup(id.Name, pos)
		if removed != nil && found == removed {
			_, found = removed.Parent().Parent().LookupParent(id.Name, pos)
		}

		switch found {
		case obj:
		case nil:
			why = fmt.Sprintf("%s is not declared at line %d", id.Name, e.line(pos))
		default:
			why = fmt.Sprintf("%s means something else at line %d", id.Name, e.line(pos))
		}
	})

	return why
}

// lookup returns what name refers to at pos, or nil.
func (e *evaluator) lookup(name string, pos token.Pos) gotypes.Object {
	_, obj := e.typesPkg.Scope().Innermost(pos).LookupParent(name, pos)
	return obj
}

// ownType returns the type of expr alone, untyped for such a constant, or nil
// when unknown: the recorded type is the one the context gave it.
func (e *evaluator) ownType(expr ast.Expr) gotypes.Type {
	info := &gotypes.Info{Types: make(map[ast.Expr]gotypes.TypeAndValue)}

	err := gotypes.CheckExpr(e.ws.FileSet, e.typesPkg, expr.Pos(), expr, info)
	if err != nil {
		return nil
	}

	return info.Types[expr].Type
}

func hasBasicInfo(t gotypes.Type, info gotypes.BasicInfo) bool {
	basic, ok := t.Underlying().(*gotypes.Basic)
	return ok && basic.Info()&info != 0
}

func isComparison(op token.Token) bool {
	switch op {
	case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		return true
	}

	return false
}

// singleFilePlan returns the plan of op that makes changes to e's file, or an
// error when the result would not compile. what names the operation.
func (e *evaluator) singleFilePlan(op types.Operation, what string, changes []types.Change, parser *analysis.GoParser) (*types.RefactoringPlan, error) {
	plan := &types.RefactoringPlan{
		Operations:    []types.Operation{op},
		Changes:       changes,
		AffectedFiles: []string{e.file.Path},
		Impact: &types.ImpactAnalysis{
			AffectedFiles:    []string{e.file.Path},
			AffectedPackages: []string{e.pkg.Path},
		},
		Reversible: true,
	}

	var importer gotypes.Importer
	if parser != nil {
		importer = parser.Importer()
	}

	err := requireCompiles(e.ws, plan, importer, what)
	if err != nil {
		return nil, err
	}

	return plan, nil
}

// constantAround finds the arithmetic around use, of type typ, that becomes
// constant with a numeric constant in its place; replaced holds for use and
// whatever else becomes constant with it. Constants have no width and take the
// type of the other operand, so convert is set when the constant must keep typ,
// and why when not even that gives the same result. outermost is the largest
// operation that becomes constant, or nil.
func (e *evaluator) constantAround(use inspector.Cursor, typ gotypes.Type, replaced func(ast.Expr) bool) (outermost *ast.BinaryExpr, convert bool, why string) {
	const inexact = gotypes.IsFloat | gotypes.IsComplex

	if !hasBasicInfo(typ, gotypes.IsNumeric) {
		return nil, false, ""
	}

	for c := use; ; c = c.Parent() {
		switch p := c.Parent().Node().(type) {
		case *ast.ParenExpr, *ast.UnaryExpr:
		case *ast.CallExpr:
			if !e.info.Types[p.Fun].IsType() {
				return outermost, convert, ""
			}

			convert = convert || hasBasicInfo(typ, inexact)
		case *ast.BinaryExpr:
			if !e.constantAfter(p.X, replaced) || !e.constantAfter(p.Y, replaced) {
				// The left operand of such a shift takes its type from the context.
				shifted := (p.Op == token.SHL || p.Op == token.SHR) && p.X == c.Node()
				return outermost, convert || shifted, ""
			}

			if isComparison(p.Op) {
				return outermost, convert || hasBasicInfo(typ, inexact), ""
			}

			result := e.info.TypeOf(p)
			if gotypes.IsInterface(result) {
				result = typ // of a type parameter
			}

			if hasBasicInfo(result, inexact) {
				return outermost, false, fmt.Sprintf("%s at line %d would become a constant, which Go computes exactly", e.text(p), e.line(p.Pos()))
			}

			outermost, convert = p, true
		default:
			return outermost, convert, ""
		}
	}
}

// constantAfter reports whether expr is constant once the expressions replaced
// holds for are.
func (e *evaluator) constantAfter(expr ast.Expr, replaced func(ast.Expr) bool) bool {
	if e.info.Types[expr].Value != nil || replaced(expr) {
		return true
	}

	switch x := expr.(type) {
	case *ast.ParenExpr:
		return e.constantAfter(x.X, replaced)
	case *ast.UnaryExpr:
		return x.Op != token.AND && x.Op != token.ARROW && e.constantAfter(x.X, replaced)
	case *ast.BinaryExpr:
		return e.constantAfter(x.X, replaced) && e.constantAfter(x.Y, replaced)
	case *ast.CallExpr:
		return e.info.Types[x.Fun].IsType() && len(x.Args) == 1 && e.constantAfter(x.Args[0], replaced)
	}

	return false
}

// unresolved returns a name in n that a type error leaves without a meaning, or "".
func (e *evaluator) unresolved(n ast.Node) string {
	name := ""

	ast.Inspect(n, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || id.Name == "_" {
			return name == ""
		}

		_, defined := e.info.Defs[id]
		_, used := e.info.Uses[id]

		if !defined && !used {
			name = id.Name
		}

		return name == ""
	})

	return name
}
