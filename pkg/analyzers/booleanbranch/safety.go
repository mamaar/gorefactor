package booleanbranch

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	gotypes "go/types"
	"slices"

	"github.com/mamaar/gorefactor/pkg/analyzers/stmtfacts"
)

// chainObstacle says why switching on the comparisons' shared source in place
// of chain could change what body does, or returns "" when it cannot.
func chainObstacle(info *gotypes.Info, body *ast.BlockStmt, chain *ast.IfStmt, details map[string]boolAssignDetail) string {
	var (
		operands []ast.Node
		values   []constant.Value
	)

	from := chain.Pos()

	for link := chain; link != nil; {
		cond := link.Cond.(*ast.Ident)
		detail := details[cond.Name]
		cmp := detail.assignNode.Rhs[0].(*ast.BinaryExpr)

		final, _ := link.Else.(*ast.BlockStmt)
		value := info.Types[cmp.Y].Value

		switch {
		case link.Init != nil:
			return "an if in the chain has an init statement"
		case detail.negated:
			return fmt.Sprintf("%s is a != comparison, which a case cannot express", cond.Name)
		case stmtfacts.BreaksOut(link.Body.List, "") || final != nil && stmtfacts.BreaksOut(final.List, ""):
			return "a break in a branch would leave the switch instead of the enclosing statement"
		case info.Uses[cond] == nil || info.Uses[cond] != info.Defs[detail.assignNode.Lhs[0].(*ast.Ident)]:
			return fmt.Sprintf("%s is not declared by the comparison", cond.Name)
		case info.Types[cmp.X].Value != nil || info.Types[cmp.X].IsNil():
			return "the comparisons share a constant, not a variable"
		case value != nil && slices.ContainsFunc(values, func(v constant.Value) bool { return sameConstant(v, value) }):
			return fmt.Sprintf("two branches compare with %s, which would be a duplicate case", value)
		}

		if value != nil {
			values = append(values, value)
		}

		operands = append(operands, cond, cmp.X, cmp.Y)
		from = min(from, detail.assignNode.Pos())
		link, _ = link.Else.(*ast.IfStmt)
	}

	if stmtfacts.HasCallOrReceive(info, operands) {
		return "a comparison contains a call or a receive, which a switch may run a different number of times"
	}

	return changeObstacle(info, body, operands, from, chain.Pos())
}

// sameConstant compares kinds first because constant.Compare panics on a mismatch.
func sameConstant(a, b constant.Value) bool {
	return a.Kind() == b.Kind() && constant.Compare(a, token.EQL, b)
}

// changeObstacle says why operands could mean something else at to than at from.
func changeObstacle(info *gotypes.Info, body *ast.BlockStmt, operands []ast.Node, from, to token.Pos) string {
	objects := make(map[gotypes.Object]bool)
	names := make(map[string]bool)
	settled := true

	for _, operand := range operands {
		ast.Inspect(operand, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				// A qualified constant needs no look at the package name.
				if info.Types[n].Value == nil {
					settled = false
				}

				ast.Inspect(n.X, func(x ast.Node) bool {
					id, ok := x.(*ast.Ident)
					if ok {
						names[id.Name] = true
						objects[info.Uses[id]] = true
					}

					return true
				})

				return false
			case *ast.IndexExpr, *ast.StarExpr:
				settled = false
			case *ast.Ident:
				names[n.Name] = true
				objects[info.Uses[n]] = true
			}

			return true
		})
	}

	for obj := range objects {
		settled = settled && neverChanges(info, body, obj)
	}

	obstacle := ""

	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil || obstacle != "" || n.Pos() >= to {
			return false
		}

		if n.Pos() < from {
			return true
		}

		id, ok := n.(*ast.Ident)
		if ok && names[id.Name] && info.Defs[id] != nil && !objects[info.Defs[id]] {
			obstacle = fmt.Sprintf("%s is redeclared between the comparisons and the branches", id.Name)
		}

		if !settled && mayChange(info, n, objects) {
			obstacle = "the compared values could change between the comparisons and the branches"
		}

		return true
	})

	if obstacle == "" && !settled && stmtfacts.HasGoto(body.List) {
		return "a goto could reach the branches after the compared values change"
	}

	return obstacle
}

// neverChanges reports whether obj keeps its value for all of body: it is not a
// variable, or a local one that nothing writes or can observe indirectly.
func neverChanges(info *gotypes.Info, body *ast.BlockStmt, obj gotypes.Object) bool {
	v, ok := obj.(*gotypes.Var)
	if !ok {
		return obj != nil
	}

	if v.Kind() == gotypes.PackageVar || stmtfacts.Captures(info, body, obj) {
		return false
	}

	written := false

	ast.Inspect(body, func(n ast.Node) bool {
		written = written || writes(info, n, map[gotypes.Object]bool{obj: true})

		return !written
	})

	return !written
}

// mayChange reports whether n itself could write one of objects or memory they
// refer to. Loops and closures count, since the branches may run again or later.
func mayChange(info *gotypes.Info, n ast.Node, objects map[gotypes.Object]bool) bool {
	switch n := n.(type) {
	case *ast.ForStmt, *ast.RangeStmt, *ast.FuncLit, *ast.SendStmt:
		return true
	case *ast.CallExpr:
		return !info.Types[n.Fun].IsType()
	case *ast.UnaryExpr:
		return n.Op == token.ARROW
	case *ast.IncDecStmt:
		_, plain := n.X.(*ast.Ident)
		return !plain || writes(info, n, objects)
	case *ast.AssignStmt:
		return writes(info, n, objects) || slices.ContainsFunc(n.Lhs, func(e ast.Expr) bool {
			_, plain := e.(*ast.Ident)
			return !plain
		})
	}

	return false
}

// writes reports whether n itself assigns to one of objects or a part of it.
func writes(info *gotypes.Info, n ast.Node, objects map[gotypes.Object]bool) bool {
	var targets []ast.Expr

	switch n := n.(type) {
	case *ast.AssignStmt:
		targets = n.Lhs
	case *ast.IncDecStmt:
		targets = []ast.Expr{n.X}
	case *ast.RangeStmt:
		targets = []ast.Expr{n.Key, n.Value}
	}

	return slices.ContainsFunc(targets, func(e ast.Expr) bool {
		for {
			switch t := e.(type) {
			case *ast.ParenExpr:
				e = t.X
			case *ast.SelectorExpr:
				e = t.X
			case *ast.IndexExpr:
				e = t.X
			case *ast.Ident:
				return info.Uses[t] != nil && objects[info.Uses[t]]
			default:
				return false
			}
		}
	})
}
