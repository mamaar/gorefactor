package missingctx

import (
	"bytes"
	"go/ast"
	"go/token"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/filedata"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// Result is the typed result returned for MCP consumption.
type Result struct {
	File         string   `json:"file"`
	Line         int      `json:"line"`
	Column       int      `json:"column"`
	FunctionName string   `json:"function_name"`
	Signature    string   `json:"signature"`
	ContextCalls []string `json:"context_calls"`
}

var Analyzer = &analysis.Analyzer{
	Name:             "missingctx",
	RunDespiteErrors: true,
	Doc:              "detects functions that should accept ctx context.Context but create context internally",
	ResultType:       reflect.TypeFor[[]*Result](),
	Run:              run,
	Requires:         []*analysis.Analyzer{filedata.Analyzer, suppress.Analyzer},
}

func run(pass *analysis.Pass) (any, error) {
	fd := pass.ResultOf[filedata.Analyzer].(*filedata.Data)
	var results []*Result

	for _, file := range pass.Files {
		results = append(results, analyzeFile(pass, file, fd.Content[file])...)
	}

	return results, nil
}

// isGoTestEntryPoint reports whether name is one go test calls itself: a
// Test, Benchmark, Fuzz or Example prefix not followed by a lowercase letter.
func isGoTestEntryPoint(name string) bool {
	for _, prefix := range []string{"Test", "Benchmark", "Fuzz", "Example"} {
		rest, ok := strings.CutPrefix(name, prefix)
		if !ok {
			continue
		}

		r, _ := utf8.DecodeRuneInString(rest)

		return rest == "" || !unicode.IsLower(r)
	}

	return false
}

func analyzeFile(pass *analysis.Pass, file *ast.File, content []byte) []*Result {
	var results []*Result
	isTestFile := strings.HasSuffix(pass.Fset.Position(file.Pos()).Filename, "_test.go")

	ast.Inspect(file, func(n ast.Node) bool {
		funcDecl, ok := n.(*ast.FuncDecl)
		if !ok {
			return true
		}

		// Signatures fixed by the toolchain cannot take a ctx parameter.
		if funcDecl.Name.Name == "main" || funcDecl.Name.Name == "init" {
			return false
		}

		if isTestFile && funcDecl.Recv == nil && isGoTestEntryPoint(funcDecl.Name.Name) {
			return false
		}

		if hasContextParam(funcDecl) {
			return false
		}

		if funcDecl.Body == nil {
			return false
		}

		calls := detectContextCreation(funcDecl.Body)
		if len(calls) == 0 || suppress.At(pass, funcDecl.Pos()) {
			return false
		}

		pos := pass.Fset.Position(funcDecl.Pos())
		sig := extractSignatureText(pass.Fset, content, funcDecl)

		pass.Report(analysis.Diagnostic{
			Pos:     funcDecl.Pos(),
			End:     funcDecl.End(),
			Message: "function creates context internally instead of accepting context.Context parameter",
		})

		results = append(results, &Result{
			File:         pos.Filename,
			Line:         pos.Line,
			Column:       pos.Column,
			FunctionName: funcDecl.Name.Name,
			Signature:    sig,
			ContextCalls: calls,
		})

		return false
	})

	return results
}

func hasContextParam(funcDecl *ast.FuncDecl) bool {
	if funcDecl.Type.Params == nil {
		return false
	}

	for _, field := range funcDecl.Type.Params.List {
		if isContextType(field.Type) {
			return true
		}
	}

	return false
}

func isContextType(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}

	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}

	return pkg.Name == "context" && sel.Sel.Name == "Context"
}

func detectContextCreation(body *ast.BlockStmt) []string {
	detached := detachedRoots(body)

	var calls []string

	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || detached[call] {
			return true
		}

		name := contextFunc(call)
		if name == "TODO" || name == "Background" {
			calls = append(calls, "context."+name+"()")
		}

		return true
	})

	return calls
}

// detachedRoots returns the context.Background() and TODO() calls that parent
// a context.With* whose cancel func outlives body, by being stored or passed
// on: such a context belongs to work the caller does not wait for.
func detachedRoots(body *ast.BlockStmt) map[*ast.CallExpr]bool {
	roots := map[*ast.CallExpr]bool{}

	ast.Inspect(body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 2 || len(assign.Rhs) != 1 {
			return true
		}

		with, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok || !strings.HasPrefix(contextFunc(with), "With") || len(with.Args) == 0 {
			return true
		}

		parent, ok := with.Args[0].(*ast.CallExpr)
		if !ok || (contextFunc(parent) != "Background" && contextFunc(parent) != "TODO") {
			return true
		}

		if cancelEscapes(body, assign.Lhs[1]) {
			roots[parent] = true
		}

		return true
	})

	return roots
}

// cancelEscapes reports whether the cancel func assigned to lhs is stored in
// something other than a local, or is read in body other than to call it.
// Locals are matched by name: the analyzer runs without type information.
func cancelEscapes(body *ast.BlockStmt, lhs ast.Expr) bool {
	local, ok := lhs.(*ast.Ident)
	if !ok {
		return true
	}

	if local.Name == "_" {
		return false
	}

	called := map[*ast.Ident]bool{}
	escapes := false

	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			id, ok := x.Fun.(*ast.Ident)
			if ok {
				called[id] = true
			}
		case *ast.Ident:
			if x != local && x.Name == local.Name && !called[x] {
				escapes = true
			}
		}

		return !escapes
	})

	return escapes
}

// contextFunc returns the name of the context package function call calls, or "".
func contextFunc(call *ast.CallExpr) string {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}

	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "context" {
		return ""
	}

	return sel.Sel.Name
}

func extractSignatureText(fset *token.FileSet, content []byte, funcDecl *ast.FuncDecl) string {
	if len(content) == 0 {
		return ""
	}

	start := fset.Position(funcDecl.Pos()).Offset

	end := fset.Position(funcDecl.Body.Lbrace).Offset
	if start < 0 || end < 0 || start >= len(content) || end > len(content) || start >= end {
		return ""
	}

	return string(bytes.TrimSpace(content[start:end]))
}
