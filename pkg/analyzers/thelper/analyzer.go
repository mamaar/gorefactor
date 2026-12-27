// Package thelper finds test helpers that are not written as ones.
package thelper

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

// Analyzer reports a function taking a *testing.T, *testing.B, *testing.F or
// testing.TB that does not start with Helper, names it unusually or takes it
// late. Tests and subtests are no helpers.
var Analyzer = &analysis.Analyzer{
	Name: "thelper",
	Doc:  "detects test helpers without t.Helper, t as a name or t first",
	Run:  run,
}

// kind is one of the testing types a helper takes.
type kind struct {
	typ  string // as types.TypeString has it
	name string // of the parameter
	test string // prefix of the functions the test runner calls with it
}

var kinds = []kind{
	{"*testing.T", "t", "Test"},
	{"*testing.B", "b", "Benchmark"},
	{"*testing.F", "f", "Fuzz"},
	{"testing.TB", "tb", ""},
}

func run(pass *analysis.Pass) (any, error) {
	exempt := subtests(pass)

	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			switch fn := n.(type) {
			case *ast.FuncDecl:
				if fn.Body != nil && !exempt[fn] {
					check(pass, fn.Name, fn.Name.Name, fn.Type, fn.Body)
				}
			case *ast.FuncLit:
				if !exempt[fn] {
					check(pass, fn, "", fn.Type, fn.Body)
				}
			}

			return true
		})
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

func check(pass *analysis.Pass, at ast.Node, funcName string, typ *ast.FuncType, body *ast.BlockStmt) {
	var params []*ast.Ident // nil for an unnamed one
	var paramTypes []string

	for _, field := range typ.Params.List {
		names := field.Names
		if names == nil {
			names = []*ast.Ident{nil}
		}

		for _, name := range names {
			params = append(params, name)
			paramTypes = append(paramTypes, typeName(pass.TypesInfo.TypeOf(field.Type)))
		}
	}

	for _, k := range kinds {
		if k.test != "" && strings.HasPrefix(funcName, k.test) {
			continue
		}

		for i, name := range params {
			if paramTypes[i] != k.typ {
				continue
			}

			// A parameter without a name cannot be used.
			if name == nil || name.Name == "_" {
				break
			}

			if i > 1 || i == 1 && paramTypes[0] != "context.Context" {
				pass.Reportf(at.Pos(), "parameter %s should be the first or after context.Context", k.typ)
			}

			if name.Name != k.name {
				pass.Reportf(at.Pos(), "parameter %s should have name %s", k.typ, k.name)
			}

			if !startsWithHelper(pass.TypesInfo, body, pass.TypesInfo.Defs[name]) {
				pass.Reportf(at.Pos(), "test helper function should start from %s.Helper()", k.name)
			}

			break
		}
	}
}

func typeName(t types.Type) string {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		return "*" + types.TypeString(types.Unalias(p.Elem()), nil)
	}

	return types.TypeString(types.Unalias(t), nil)
}

func startsWithHelper(info *types.Info, body *ast.BlockStmt, param types.Object) bool {
	if len(body.List) == 0 {
		return false
	}

	stmt, ok := body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}

	call, ok := stmt.X.(*ast.CallExpr)
	if !ok {
		return false
	}

	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Helper" {
		return false
	}

	recv, ok := sel.X.(*ast.Ident)

	return ok && info.Uses[recv] == param
}

// subtests returns the functions of the package that Run, Fuzz or synctest is
// given:
// those named, those written in place and those a call there returns.
func subtests(pass *analysis.Pass) map[ast.Node]bool {
	info := pass.TypesInfo
	decls := make(map[types.Object]*ast.FuncDecl)

	for _, file := range pass.Files {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				decls[info.Defs[fn.Name]] = fn
			}
		}
	}

	found := make(map[ast.Node]bool)

	mark := func(e ast.Expr) {
		switch e := ast.Unparen(e).(type) {
		case *ast.FuncLit:
			found[e] = true
		case *ast.Ident:
			if fn := decls[info.Uses[e]]; fn != nil {
				found[fn] = true
			}
		case *ast.SelectorExpr:
			if fn := decls[info.Uses[e.Sel]]; fn != nil {
				found[fn] = true
			}
		case *ast.CallExpr:
			if fn := decls[typeutil.Callee(info, e)]; fn != nil && fn.Body != nil {
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					if ret, ok := n.(*ast.ReturnStmt); ok {
						for _, result := range ret.Results {
							if lit, ok := ast.Unparen(result).(*ast.FuncLit); ok {
								found[lit] = true
							}
						}
					}

					return true
				})
			}
		}
	}

	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}

			if fn, ok := typeutil.Callee(info, call).(*types.Func); ok {
				switch fn.FullName() {
				case "(*testing.T).Run", "(*testing.B).Run", "(*testing.F).Fuzz", "testing/synctest.Test":
					mark(call.Args[len(call.Args)-1])
				}
			}

			return true
		})
	}

	return found
}
