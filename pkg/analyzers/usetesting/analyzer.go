// Package usetesting finds calls that a method of testing.TB replaces in tests.
package usetesting

import (
	"go/ast"
	"go/constant"
	"go/types"
	"go/version"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
)

// Analyzer reports os.MkdirTemp, os.CreateTemp in the default directory,
// os.Setenv and os.Chdir in a function that has a testing value to do it with.
var Analyzer = &analysis.Analyzer{
	Name: "usetesting",
	Doc:  "detects os calls that the testing package replaces",
	Run:  run,
}

// testingTypes are the types with these methods.
var testingTypes = map[string]bool{
	"*testing.T": true, "*testing.B": true, "*testing.F": true, "testing.TB": true,
}

// scope is what a report needs of the innermost function with a testing value.
type scope struct {
	param string // the name to call the method on
	fn    string
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		for _, decl := range file.Decls {
			c := checker{pass: pass, chdir: hasChdir(pass, file), parallel: callsParallel(pass.TypesInfo, decl)}

			if fn, ok := decl.(*ast.FuncDecl); ok {
				if s, found := enter(pass.TypesInfo, fn.Type, fn.Name.Name); found && fn.Body != nil {
					c.inspect(fn.Body, s)

					continue
				}
			}

			c.inspect(decl, scope{})
		}
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// hasChdir reports whether file is of a Go version that has t.Chdir.
func hasChdir(pass *analysis.Pass, file *ast.File) bool {
	v := pass.TypesInfo.FileVersions[file]

	return v == "" || version.Compare(v, "go1.24") >= 0
}

// enter returns the scope of a function that takes a testing value.
func enter(info *types.Info, typ *ast.FuncType, fn string) (scope, bool) {
	for _, field := range typ.Params.List {
		if !testingTypes[types.TypeString(types.Unalias(info.TypeOf(field.Type)), nil)] {
			continue
		}

		if len(field.Names) == 0 || field.Names[0].Name == "_" {
			return scope{"<t/b>", fn}, true
		}

		return scope{field.Names[0].Name, fn}, true
	}

	return scope{}, false
}

// callsParallel reports whether a test in decl runs in parallel, which rules
// out t.Setenv and t.Chdir in it and in its subtests.
func callsParallel(info *types.Info, decl ast.Decl) bool {
	found := false

	ast.Inspect(decl, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && typeinfo.CalleeName(info, call) == "(*testing.T).Parallel" {
			found = true
		}

		return !found
	})

	return found
}

type checker struct {
	pass     *analysis.Pass
	chdir    bool
	parallel bool
}

// inspect reports the calls in n; s is empty outside functions with a testing
// value.
func (c checker) inspect(n ast.Node, s scope) {
	info := c.pass.TypesInfo

	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			if inner, ok := enter(info, n.Type, "anonymous function"); ok {
				c.inspect(n.Body, inner)

				return false
			}
		case *ast.CallExpr:
			if s.param != "" && c.isDefaultCreateTemp(n) {
				c.pass.Reportf(n.Pos(), `os.CreateTemp("", ...) could be replaced by os.CreateTemp(%s.TempDir(), ...) in %s`,
					s.param, s.fn)
			}
		case *ast.SelectorExpr:
			if s.param != "" {
				c.use(n, s)
			}
		}

		return true
	})
}

func (c checker) isDefaultCreateTemp(call *ast.CallExpr) bool {
	fn, ok := typeutil.Callee(c.pass.TypesInfo, call).(*types.Func)
	if !ok || fn.FullName() != "os.CreateTemp" {
		return false
	}

	dir := c.pass.TypesInfo.Types[call.Args[0]].Value

	return dir != nil && constant.StringVal(dir) == ""
}

// use reports a function that a method of the testing value replaces.
func (c checker) use(sel *ast.SelectorExpr, s scope) {
	fn, ok := c.pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	if !ok {
		return
	}

	var method string

	switch fn.FullName() {
	case "os.MkdirTemp":
		method = "TempDir"
	case "os.Setenv":
		if c.parallel {
			return
		}

		method = "Setenv"
	case "os.Chdir":
		if !c.chdir || c.parallel {
			return
		}

		method = "Chdir"
	default:
		return
	}

	c.pass.Reportf(sel.Pos(), "%s() could be replaced by %s.%s() in %s", fn.FullName(), s.param, method, s.fn)
}
