// Package writeonly finds local variables that are only written, and the
// writes that can go with them.
package writeonly

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"slices"
	"sort"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/filedata"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
	"github.com/mamaar/gorefactor/pkg/analyzers/toolcall"
)

// Result is a local variable nothing reads.
type Result struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	Variable string `json:"variable"`
	Function string `json:"function"`
	// Writes counts the statements that write the variable.
	Writes int `json:"writes"`
	// Fixable reports whether a fix removes the variable and its writes.
	Fixable bool `json:"fixable"`
	// Reason says why a variable that is not fixable stays.
	Reason string `json:"reason,omitempty"`
	// Group names the findings one fix removes together.
	Group string `json:"group"`
}

// Analyzer reports local variables that are declared and written but never
// read: assigned, incremented, appended to, or filled as a map or struct.
var Analyzer = &analysis.Analyzer{
	Name:       "writeonly",
	Doc:        "detects local variables that are only written",
	ResultType: reflect.TypeFor[[]Result](),
	Requires:   []*analysis.Analyzer{filedata.Analyzer, suppress.Analyzer},
	Run:        run,
}

// prog is what the files of one pass share.
type prog struct {
	pass   *analysis.Pass
	info   *types.Info
	usesOf map[*types.Var][]*ast.Ident
}

func run(pass *analysis.Pass) (any, error) {
	content := pass.ResultOf[filedata.Analyzer].(*filedata.Data).Content
	p := &prog{pass: pass, info: pass.TypesInfo, usesOf: make(map[*types.Var][]*ast.Ident)}

	for id, obj := range p.info.Uses {
		if v, ok := obj.(*types.Var); ok {
			p.usesOf[v] = append(p.usesOf[v], id)
		}
	}

	var results []Result

	for _, file := range pass.Files {
		s := &scan{
			prog: p, file: file, content: content[file],
			bad: make(map[*types.Var]bool), badElem: make(map[*types.Var]bool),
			selfAppend: make(map[*ast.CallExpr]bool),
			cands:      make(map[*types.Var]*ast.Ident), pureLHS: make(map[*ast.Ident]bool),
			isElse: make(map[*ast.IfStmt]bool), declStmts: make(map[*ast.GenDecl]*ast.DeclStmt),
			siteOf: make(map[ast.Node]*site), byVar: make(map[*types.Var][]*site),
			targetID: make(map[*ast.Ident]bool), uses: make(map[*types.Var][]use),
		}

		results = append(results, s.report()...)
	}

	return results, nil
}

// suppressed reports whether the source opts the variable out, anywhere it appears.
func (p *prog) suppressed(uses []*ast.Ident, decl *ast.Ident) bool {
	return suppress.At(p.pass, decl.Pos()) || slices.ContainsFunc(uses, func(id *ast.Ident) bool { return suppress.At(p.pass, id.Pos()) })
}

func (s *scan) report() []Result {
	s.collect()
	s.markSelfAppends()
	s.findSites()

	sol := s.solve()
	fixes := s.fixes(sol)
	g := s.newGone(sol.del)

	var results []Result

	for _, v := range s.order {
		if len(s.byVar[v]) == 0 || !s.onlyWrittenToItself(v, g) || !sol.del[v] && sol.why[v] == "" {
			continue
		}

		id := s.cands[v]
		pos := s.pass.Fset.PositionFor(id.Pos(), false)
		res := Result{
			File: pos.Filename, Line: pos.Line, Column: pos.Column, Variable: v.Name(),
			Function: s.functionAt(id.Pos()), Writes: len(s.byVar[v]), Fixable: sol.del[v],
			Reason: sol.why[v], Group: s.groupName(id),
		}

		d := analysis.Diagnostic{Pos: id.Pos(), End: id.End()}

		if fix, ok := fixes[v]; ok {
			res.Group = fix.group
			d.Message = fmt.Sprintf("write-only variable %s: delete it and its writes with %s", v.Name(),
				toolcall.Format("fix_write_only_locals", toolcall.Arg{Name: "package", Value: s.pass.Pkg.Path()}))
			d.SuggestedFixes = []analysis.SuggestedFix{{Message: "Delete write-only variable " + v.Name(), TextEdits: fix.edits}}
		} else {
			d.Message = fmt.Sprintf("write-only variable %s, not fixable: %s", v.Name(), res.Reason)
		}

		s.pass.Report(d)

		results = append(results, res)
	}

	sort.SliceStable(results, func(i, j int) bool {
		return results[i].File < results[j].File || results[i].File == results[j].File && results[i].Line < results[j].Line
	})

	return results
}

// groupName names a group of findings by the position of one variable.
func (s *scan) groupName(id *ast.Ident) string {
	pos := s.pass.Fset.PositionFor(id.Pos(), false)

	return fmt.Sprintf("%s:%d:%d", pos.Filename, pos.Line, pos.Column)
}

func (s *scan) functionAt(pos token.Pos) string {
	for _, d := range s.file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Pos() <= pos && pos < fn.End() {
			return fn.Name.Name
		}
	}

	return ""
}
