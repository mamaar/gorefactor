// Package unusedparam finds parameters that no body reads or that every caller
// passes the same constant for.
package unusedparam

import (
	"fmt"
	"go/ast"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/ctxbackground"
	"github.com/mamaar/gorefactor/pkg/analyzers/module"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
	"github.com/mamaar/gorefactor/pkg/analyzers/toolcall"
	"github.com/mamaar/gorefactor/pkg/refactor"
)

// Analyzer reports parameters the function can do without, judged by the calls
// in the module under every build configuration.
var Analyzer = &analysis.Analyzer{
	Name:     "unusedparam",
	Doc:      "detects parameters no body reads or every caller passes the same constant for",
	Requires: []*analysis.Analyzer{module.Analyzer, suppress.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	m := pass.ResultOf[module.Analyzer].(*module.Module)
	if m == nil {
		return nil, nil //nolint:nilnil // an analyzer without a result
	}

	unread, err := m.UnusedParams()
	if err != nil {
		return nil, err
	}

	for _, f := range unread {
		reportUnread(pass, m, f)
	}

	same, err := m.SameArguments()
	if err != nil {
		return nil, err
	}

	for _, f := range same {
		decl := funcAt(pass, f.File, f.Line, f.Column)
		if decl == nil {
			continue
		}

		param := paramOf(decl, f.Index)
		if !suppress.At(pass, param.Pos()) {
			pass.ReportRangef(param, "every call of %s passes %s for %s: drop the parameter", f.Function, f.Value, f.Param)
		}
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// reportUnread reports f with the call that removes the parameter, or renames it
// to _ where the signature has to stay.
func reportUnread(pass *analysis.Pass, m *module.Module, f refactor.UnusedParamFinding) {
	if !f.Fixable && (f.Blank || strings.HasSuffix(f.File, "_test.go")) {
		return
	}

	decl := funcAt(pass, f.File, f.Line, f.Column)
	if decl == nil || missesContext(pass.TypesInfo, decl, f.Index) {
		return
	}

	param := paramOf(decl, f.Index)
	if suppress.At(pass, param.Pos()) {
		return
	}

	name := f.Param
	if f.Blank {
		name = fmt.Sprint(f.Index + 1)
	}

	d := analysis.Diagnostic{
		Pos: param.Pos(), End: param.End(),
		Message: fmt.Sprintf("parameter %s of %s is never read: ", name, f.Function),
	}

	if f.Fixable {
		d.Message += "remove it with " + removeCall(m, f)
	} else {
		d.Message += "rename it to _"
		d.SuggestedFixes = []analysis.SuggestedFix{{
			Message:   "Rename the parameter to _",
			TextEdits: []analysis.TextEdit{{Pos: param.Pos(), End: param.End(), NewText: []byte("_")}},
		}}
	}

	pass.Report(d)
}

// paramSpec is a parameter the way change_signature takes it.
type paramSpec struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

func removeCall(m *module.Module, f refactor.UnusedParamFinding) string {
	params := make([]paramSpec, len(f.Params))
	for i, p := range f.Params {
		params[i] = paramSpec(p)
	}

	args := []toolcall.Arg{
		{Name: "function_name", Value: f.Function},
		{Name: "source_file", Value: m.Rel(f.File)},
		{Name: "subcommand", Value: "remove_param"},
		{Name: "params", Value: slices.Delete(params, f.Index, f.Index+1)},
	}
	if f.Propagate {
		args = append(args, toolcall.Arg{Name: "propagate", Value: true})
	}

	return toolcall.Format("change_signature", args...)
}

// missesContext reports whether the parameter is a context that the body makes a
// new root context instead of: ctxbackground's fix reads it.
func missesContext(info *types.Info, decl *ast.FuncDecl, index int) bool {
	fn := info.Defs[decl.Name].(*types.Func)
	if !ctxbackground.IsContext(fn.Signature().Params().At(index).Type()) {
		return false
	}

	found := false

	ast.Inspect(decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		found = found || (ok && ctxbackground.CreatesRoot(info, call))

		return !found
	})

	return found
}

// funcAt returns the function whose name is at line and column of file, or nil
// if the pass does not cover the file.
func funcAt(pass *analysis.Pass, file string, line, column int) *ast.FuncDecl {
	pos, ok := module.Pos(pass, file, line, column)
	if !ok {
		return nil
	}

	for _, f := range pass.Files {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Name.Pos() == pos {
				return fn
			}
		}
	}

	return nil
}

// paramOf returns the name of a parameter, or its type if it has none.
func paramOf(decl *ast.FuncDecl, index int) ast.Node {
	var params []ast.Node

	for _, field := range decl.Type.Params.List {
		for _, name := range field.Names {
			params = append(params, name)
		}

		if len(field.Names) == 0 {
			params = append(params, field.Type)
		}
	}

	return params[index]
}
