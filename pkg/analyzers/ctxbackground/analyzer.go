// Package ctxbackground finds calls of context.Background and context.TODO in
// functions that already have a context.
package ctxbackground

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// Analyzer reports new root contexts in functions with a context parameter.
var Analyzer = &analysis.Analyzer{
	Name:     "ctxbackground",
	Doc:      "detects context.Background and context.TODO in functions that have a context.Context parameter",
	Requires: []*analysis.Analyzer{inspect.Analyzer, suppress.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	in := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)

	for cur := range in.Root().Preorder((*ast.CallExpr)(nil)) {
		call := cur.Node().(*ast.CallExpr)

		if !CreatesRoot(pass.TypesInfo, call) || suppress.At(pass, call.Pos()) {
			continue
		}

		checkCall(pass, cur, call)
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// CreatesRoot reports whether call is context.Background() or context.TODO().
func CreatesRoot(info *types.Info, call *ast.CallExpr) bool {
	fn := typeutil.StaticCallee(info, call)
	return fn != nil && (fn.FullName() == "context.Background" || fn.FullName() == "context.TODO")
}

func checkCall(pass *analysis.Pass, cur inspector.Cursor, call *ast.CallExpr) {
	params, body, outlives := contextParams(pass.TypesInfo, cur)
	if len(params) == 0 {
		return
	}

	message := types.ExprString(call) + " ignores the "

	param := firstNamed(params)
	if param == nil {
		pass.ReportRangef(call, "%scontext parameter: name it and use it", message)
		return
	}

	if inNilGuard(pass.TypesInfo, cur, param) {
		return
	}

	message += "parameter " + param.Name()

	if !visible(pass, call, param) || assignedTo(pass.TypesInfo, cur, param) {
		pass.ReportRangef(call, "%s", message)
		return
	}

	replacement := param.Name()
	if outlives || storedInField(cur) || detaches(pass.TypesInfo, body, param, call.Pos()) {
		replacement = withoutCancel(call, param)
	}

	pass.Report(analysis.Diagnostic{
		Pos:     call.Pos(),
		End:     call.End(),
		Message: message + ": use " + replacement,
		SuggestedFixes: []analysis.SuggestedFix{{
			Message:   "Use " + replacement,
			TextEdits: []analysis.TextEdit{{Pos: call.Pos(), End: call.End(), NewText: []byte(replacement)}},
		}},
	})
}

// contextParams returns the context parameters of the innermost function around
// cur that has any, and its body. outlives reports whether the code at cur may
// run after that function was cancelled or returned: it is in a go or defer
// statement or in a function literal.
func contextParams(info *types.Info, cur inspector.Cursor) (params []*types.Var, body *ast.BlockStmt, outlives bool) {
	for c := range cur.Enclosing((*ast.FuncDecl)(nil), (*ast.FuncLit)(nil), (*ast.GoStmt)(nil), (*ast.DeferStmt)(nil)) {
		var signature *types.Signature

		switch n := c.Node().(type) {
		case *ast.FuncDecl:
			signature, body = info.Defs[n.Name].(*types.Func).Signature(), n.Body
		case *ast.FuncLit:
			signature, body = info.TypeOf(n).(*types.Signature), n.Body
		default:
			outlives = true
			continue
		}

		for v := range signature.Params().Variables() {
			if IsContext(v.Type()) {
				params = append(params, v)
			}
		}

		if len(params) > 0 {
			return params, body, outlives
		}

		outlives = true
	}

	return nil, nil, false
}

// IsContext reports whether t is context.Context.
func IsContext(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}

	obj := named.Obj()

	return obj.Pkg() != nil && obj.Pkg().Path() == "context" && obj.Name() == "Context"
}

func firstNamed(params []*types.Var) *types.Var {
	for _, p := range params {
		if p.Name() != "" && p.Name() != "_" {
			return p
		}
	}

	return nil
}

// inNilGuard reports whether cur is in the body of an if that found param nil.
func inNilGuard(info *types.Info, cur inspector.Cursor, param *types.Var) bool {
	for c := range cur.Enclosing((*ast.IfStmt)(nil)) {
		stmt := c.Node().(*ast.IfStmt)

		cond, ok := ast.Unparen(stmt.Cond).(*ast.BinaryExpr)
		if !ok || cond.Op != token.EQL || cur.Node().Pos() < stmt.Body.Pos() || cur.Node().Pos() > stmt.Body.End() {
			continue
		}

		if (refersTo(info, cond.X, param) && info.Types[cond.Y].IsNil()) || (refersTo(info, cond.Y, param) && info.Types[cond.X].IsNil()) {
			return true
		}
	}

	return false
}

// visible reports whether param's name means param at call.
func visible(pass *analysis.Pass, call *ast.CallExpr, param *types.Var) bool {
	scope := pass.Pkg.Scope().Innermost(call.Pos())
	if scope == nil {
		return false
	}

	_, obj := scope.LookupParent(param.Name(), call.Pos())

	return obj == param
}

// assignedTo reports whether cur is the value an assignment stores in param.
func assignedTo(info *types.Info, cur inspector.Cursor, param *types.Var) bool {
	assign, ok := cur.Parent().Node().(*ast.AssignStmt)
	if !ok {
		return false
	}

	for i, rhs := range assign.Rhs {
		if rhs == cur.Node() {
			return refersTo(info, assign.Lhs[i], param)
		}
	}

	return false
}

// storedInField reports whether the statement around cur keeps a context in a
// struct.
func storedInField(cur inspector.Cursor) bool {
	for c := range cur.Enclosing((*ast.CompositeLit)(nil), (*ast.AssignStmt)(nil)) {
		assign, ok := c.Node().(*ast.AssignStmt)
		if !ok {
			return true
		}

		return slices.ContainsFunc(assign.Lhs, func(e ast.Expr) bool {
			_, ok := e.(*ast.SelectorExpr)
			return ok
		})
	}

	return false
}

// detaches reports whether body starts a goroutine, which may outlive param, or
// asks param before pos if it was cancelled.
func detaches(info *types.Info, body *ast.BlockStmt, param *types.Var, pos token.Pos) bool {
	found := false

	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.GoStmt:
			found = true
		case *ast.SelectorExpr:
			found = found || (n.Pos() < pos && (n.Sel.Name == "Done" || n.Sel.Name == "Err") && refersTo(info, n.X, param))
		}

		return !found
	})

	return found
}

func refersTo(info *types.Info, e ast.Expr, param *types.Var) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && info.Uses[id] == param
}

// withoutCancel names the context package the way call does.
func withoutCancel(call *ast.CallExpr, param *types.Var) string {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return fmt.Sprintf("WithoutCancel(%s)", param.Name())
	}

	return fmt.Sprintf("%s.WithoutCancel(%s)", types.ExprString(sel.X), param.Name())
}
