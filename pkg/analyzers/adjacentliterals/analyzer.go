// Package adjacentliterals finds string literals concatenated on one line that
// one literal could spell.
package adjacentliterals

import (
	"go/ast"
	"go/token"
	"reflect"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/filedata"
	"github.com/mamaar/gorefactor/pkg/analyzers/srctext"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// Result is a run of literals and the one to write instead.
type Result struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// Analyzer reports neighbouring string literals of a concatenation. Those on
// different lines are taken to be split on purpose.
var Analyzer = &analysis.Analyzer{
	Name:             "adjacentliterals",
	Doc:              "detects string literals concatenated on one line",
	RunDespiteErrors: true,
	ResultType:       reflect.TypeFor[[]Result](),
	Requires:         []*analysis.Analyzer{filedata.Analyzer, suppress.Analyzer},
	Run:              run,
}

func run(pass *analysis.Pass) (any, error) {
	content := pass.ResultOf[filedata.Analyzer].(*filedata.Data).Content

	var results []Result

	for _, file := range pass.Files {
		inner := make(map[ast.Expr]bool) // left operands of a + already looked at

		ast.Inspect(file, func(n ast.Node) bool {
			sum, ok := n.(*ast.BinaryExpr)
			if !ok || sum.Op != token.ADD {
				return true
			}

			inner[sum.X] = true
			if inner[sum] {
				return true
			}

			for _, r := range srctext.LiteralRuns(pass.Fset, content[file], sum, func(e ast.Expr) string { return source(pass, content[file], e) }) {
				if !suppress.At(pass, r.Literals[0].Pos()) {
					results = append(results, report(pass, content[file], r))
				}
			}

			return true
		})
	}

	return results, nil
}

// source returns the source of the string literal e, or "" for any other expression.
func source(pass *analysis.Pass, content []byte, e ast.Expr) string {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return ""
	}

	return srctext.ExprText(pass.Fset, content, lit)
}

func report(pass *analysis.Pass, content []byte, r srctext.LiteralRun) Result {
	start, end := r.Literals[0].Pos(), r.Literals[len(r.Literals)-1].End()

	pass.Report(analysis.Diagnostic{
		Pos: start, End: end,
		Message: "adjacent string literals: write " + r.Text,
		SuggestedFixes: []analysis.SuggestedFix{{
			Message:   "Replace adjacent string literals with one",
			TextEdits: []analysis.TextEdit{{Pos: start, End: end, NewText: []byte(r.Text)}},
		}},
	})

	file := pass.Fset.File(start)
	pos := pass.Fset.Position(start)

	return Result{
		File: pos.Filename, Line: pos.Line, Column: pos.Column,
		Before: string(content[file.Offset(start):file.Offset(end)]), After: r.Text,
	}
}
