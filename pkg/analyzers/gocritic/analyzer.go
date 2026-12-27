// Package gocritic holds the checks that go-critic enables by default, written
// from their documented behaviour. Each message starts with its checker's name.
package gocritic

import (
	"fmt"
	"go/ast"
	"go/printer"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

// Analyzer reports likely mistakes and needlessly roundabout code.
var Analyzer = &analysis.Analyzer{
	Name: "gocritic",
	Doc:  "runs the checks that go-critic enables by default",
	Run:  run,
}

type checker struct {
	*analysis.Pass
	chained map[*ast.IfStmt]bool // the ifs that continue a chain
}

func run(pass *analysis.Pass) (any, error) {
	c := checker{Pass: pass, chained: make(map[*ast.IfStmt]bool)}

	for _, file := range pass.Files {
		c.comments(file)

		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				c.capitalized(fn)
				c.exitAfterDefer(fn)
			}
		}

		ast.Inspect(file, c.node)
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

func (c checker) node(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.CallExpr:
		c.call(n)
	case *ast.BinaryExpr:
		c.binary(n)
	case *ast.StarExpr:
		c.star(n)
	case *ast.SelectorExpr:
		c.derefSelector(n)
	case *ast.IndexExpr:
		c.index(n)
	case *ast.SliceExpr:
		c.slice(n)
	case *ast.TypeAssertExpr:
		c.assertion(n)
	case *ast.FuncLit:
		c.lambda(n)
	case *ast.CompositeLit:
		c.mapKeys(n)
	case *ast.AssignStmt:
		c.assignment(n)
	case *ast.ForStmt:
		c.loopCondition(n)
	case *ast.IfStmt:
		c.ifStmt(n)
	case *ast.SwitchStmt:
		c.switchStmt(n)
	case *ast.TypeSwitchStmt:
		c.typeSwitch(n)
	case *ast.SelectStmt:
		c.duplicateCases(n.Body)
	case *ast.BlockStmt:
		c.statements(n.List)
	case *ast.CaseClause:
		c.statements(n.Body)
	case *ast.CommClause:
		c.statements(n.Body)
	}

	return true
}

func (c checker) report(pos token.Pos, name, format string, args ...any) {
	c.Report(analysis.Diagnostic{Pos: pos, Category: name, Message: name + ": " + fmt.Sprintf(format, args...)})
}

// text returns the source of n, printed afresh.
func (c checker) text(n ast.Node) string {
	var b strings.Builder

	// A Builder takes every write, and the node comes from the parser.
	_ = printer.Fprint(&b, c.Fset, n)

	return b.String()
}

func (c checker) same(a, b ast.Node) bool {
	return c.text(a) == c.text(b)
}

// callee returns the full name of the function or builtin that call names, such
// as "strings.Index" or "(*log.Logger).Fatal", else "".
func (c checker) callee(call *ast.CallExpr) string {
	switch fn := typeutil.Callee(c.TypesInfo, call).(type) {
	case *types.Func:
		return fn.FullName()
	case *types.Builtin:
		return fn.Name()
	}

	return ""
}

// pure reports whether two evaluations of e give one value: it calls nothing
// but conversions and receives nothing.
func (c checker) pure(e ast.Expr) bool {
	pure := true

	ast.Inspect(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			pure = pure && c.TypesInfo.Types[n.Fun].IsType()
		case *ast.UnaryExpr:
			pure = pure && n.Op != token.ARROW
		case *ast.FuncLit:
			return false
		}

		return pure
	})

	return pure
}

func (c checker) isConstInt(e ast.Expr, want string) bool {
	v := c.TypesInfo.Types[e].Value

	return v != nil && v.String() == want
}

// oneOf reports whether s is one of the words of list.
func oneOf(s, list string) bool {
	return slices.Contains(strings.Fields(list), s)
}
