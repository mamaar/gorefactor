package staticcheck

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
)

// The SA checks, which find likely mistakes.
var (
	SA4004 = newCheck("SA4004", "loops that run only once", inFunctions(oneRound))
	SA6003 = newCheck("SA6003", "conversions to runes only to range over them", runeSlice)
	SA9003 = newCheck("SA9003", "empty if and else branches", emptyBranches)
	SA9008 = newCheck("SA9008", "uses of the zero value a failed type assertion left", failedAssertion)
)

func oneRound(pass *analysis.Pass, n ast.Node) {
	var body *ast.BlockStmt

	switch loop := n.(type) {
	case *ast.ForStmt:
		body = loop.Body
	case *ast.RangeStmt:
		// Leaving after one element is how to take one of a map's or an iterator's.
		switch typeinfo.Core(pass.TypesInfo.TypeOf(loop.X)).(type) {
		case *types.Map, *types.Signature:
			return
		}

		body = loop.Body
	default:
		return
	}

	exit, branches := unconditionalExit(body)
	if exit != nil && branches && !continues(body) {
		pass.Reportf(exit.Pos(), "the surrounding loop is unconditionally terminated")
	}
}

// unconditionalExit returns the statement of body that always leaves the loop,
// and whether another could keep it from being reached.
func unconditionalExit(body *ast.BlockStmt) (exit ast.Stmt, branches bool) {
	for _, stmt := range body.List {
		switch stmt := stmt.(type) {
		case *ast.BranchStmt:
			// Whatever loop a break here names, it leaves this one.
			if stmt.Tok == token.BREAK {
				exit = stmt
			}
		case *ast.ReturnStmt:
			exit = stmt
		case *ast.LabeledStmt, *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			branches = true
		}
	}

	return exit, branches
}

// continues reports whether something in body goes on to another round, of
// this loop or one inside it.
func continues(body *ast.BlockStmt) bool {
	found := false

	ast.Inspect(body, func(n ast.Node) bool {
		if b, ok := n.(*ast.BranchStmt); ok {
			found = found || b.Tok == token.CONTINUE || b.Tok == token.GOTO
		}

		return !found
	})

	return found
}

// emptyBranches reports the empty branches of the declared functions, but for
// examples, which show where a caller's code would go.
func emptyBranches(pass *analysis.Pass, n ast.Node) {
	fn, ok := n.(*ast.FuncDecl)
	if !ok || inTest(pass, fn.Pos()) && strings.HasPrefix(fn.Name.Name, "Example") {
		return
	}

	inFunctions(emptyBranch)(pass, n)
}

func emptyBranch(pass *analysis.Pass, n ast.Node) {
	stmt, ok := n.(*ast.IfStmt)
	if !ok {
		return
	}

	if len(stmt.Body.List) == 0 && (stmt.Else == nil || isEmptyBlock(stmt.Else)) {
		pass.Reportf(stmt.Pos(), "empty branch")
	}

	if isEmptyBlock(stmt.Else) {
		pass.Reportf(stmt.Else.Pos(), "empty branch")
	}
}

func isEmptyBlock(s ast.Stmt) bool {
	block, ok := s.(*ast.BlockStmt)

	return ok && len(block.List) == 0
}

func failedAssertion(pass *analysis.Pass, n ast.Node) {
	stmt, ok := n.(*ast.IfStmt)
	if !ok || stmt.Else == nil {
		return
	}

	assign, ok := stmt.Init.(*ast.AssignStmt)
	if !ok || assign.Tok != token.DEFINE || len(assign.Lhs) != 2 || len(assign.Rhs) != 1 {
		return
	}

	assert, ok := assign.Rhs[0].(*ast.TypeAssertExpr)
	if !ok {
		return
	}

	value, ok := assign.Lhs[0].(*ast.Ident)
	asserted, also := assert.X.(*ast.Ident)

	cond, cok := stmt.Cond.(*ast.Ident)
	if !ok || !also || !cok || value.Name != asserted.Name || pass.TypesInfo.Uses[cond] != pass.TypesInfo.ObjectOf(assign.Lhs[1].(*ast.Ident)) {
		return
	}

	shadow := pass.TypesInfo.Defs[value]
	if shadow == nil || assignsTo(pass, stmt.Else, shadow) {
		return
	}

	ast.Inspect(stmt.Else, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && pass.TypesInfo.Uses[id] == shadow {
			pass.Reportf(id.Pos(), "%s refers to the result of a failed type assertion and is a zero value, "+
				"not the value that was being type-asserted", id.Name)
		}

		return true
	})
}

func assignsTo(pass *analysis.Pass, s ast.Stmt, v types.Object) bool {
	found := false

	ast.Inspect(s, func(n ast.Node) bool {
		if a, ok := n.(*ast.AssignStmt); ok {
			for _, lhs := range a.Lhs {
				id, ok := lhs.(*ast.Ident)
				found = found || ok && pass.TypesInfo.Uses[id] == v
			}
		}

		return !found
	})

	return found
}
