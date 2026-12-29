// Package errorlint finds code that misses wrapped errors.
package errorlint

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/mamaar/gorefactor/pkg/analyzers/filedata"
)

// Analyzer reports errors formatted by fmt.Errorf without %w, comparisons of an
// error with == or switch, and type assertions on an error.
var Analyzer = &analysis.Analyzer{
	Name:     "errorlint",
	Doc:      "detects error handling that wrapping breaks",
	Run:      run,
	Requires: []*analysis.Analyzer{filedata.Analyzer},
}

var (
	errorType = types.Universe.Lookup("error").Type()
	errorIfc  = errorType.Underlying().(*types.Interface)
)

const (
	compareMsg = "comparing with %s will fail on wrapped errors, use errors.Is"
	switchMsg  = "switch on an error will fail on wrapped errors, use errors.Is"
	assertMsg  = "type assertion on error will fail on wrapped errors, use errors.As"
	typesMsg   = "type switch on error will fail on wrapped errors, use errors.As"
)

type checker struct {
	pass *analysis.Pass
	// sources holds what was assigned to each variable.
	sources map[types.Object][]ast.Expr
	// uses counts the reads and writes of each object after its declaration.
	uses map[types.Object]int
	// assertionFixes holds the edits for the type assertions that have a fix.
	assertionFixes map[*ast.TypeAssertExpr][]analysis.TextEdit

	file    *ast.File
	content []byte
}

func run(pass *analysis.Pass) (any, error) {
	c := &checker{
		pass: pass, sources: assignments(pass), uses: make(map[types.Object]int),
		assertionFixes: make(map[*ast.TypeAssertExpr][]analysis.TextEdit),
	}

	for _, obj := range pass.TypesInfo.Uses {
		c.uses[obj]++
	}

	contents := pass.ResultOf[filedata.Analyzer].(*filedata.Data).Content

	for _, file := range pass.Files {
		c.file, c.content = file, contents[file]

		for _, decl := range file.Decls {
			// An Is method is where errors.Is compares.
			fn, ok := decl.(*ast.FuncDecl)
			c.inspect(decl, ok && fn.Recv != nil && fn.Name.Name == "Is")
		}
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

func (c *checker) inspect(decl ast.Decl, inIs bool) {
	ast.Inspect(decl, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			c.errorf(call)
		}

		if inIs {
			return true
		}

		switch n := n.(type) {
		case *ast.BlockStmt:
			c.findAssertionFixes(n.List)
		case *ast.CaseClause:
			c.findAssertionFixes(n.Body)
		case *ast.CommClause:
			c.findAssertionFixes(n.Body)
		case *ast.BinaryExpr:
			c.comparison(n)
		case *ast.SwitchStmt:
			c.switchOn(n)
		case *ast.TypeAssertExpr:
			c.assertion(n)
		case *ast.TypeSwitchStmt:
			c.typeSwitch(n)
		}

		return true
	})
}

func (c *checker) isErrorInterface(e ast.Expr) bool {
	t := c.pass.TypesInfo.TypeOf(e)

	return t != nil && types.Identical(types.Unalias(t), errorType)
}

func (c *checker) comparison(cmp *ast.BinaryExpr) {
	info := c.pass.TypesInfo
	if (cmp.Op != token.EQL && cmp.Op != token.NEQ) || info.Types[cmp.X].IsNil() || info.Types[cmp.Y].IsNil() {
		return
	}

	if (c.isErrorInterface(cmp.X) || c.isErrorInterface(cmp.Y)) && !c.unwrapped(cmp.X, cmp.Y) && !c.unwrapped(cmp.Y, cmp.X) {
		c.report(cmp.Pos(), fmt.Sprintf(compareMsg, cmp.Op), c.comparisonFix(cmp))
	}
}

// switchOn reports the first case of a switch on an error that compares.
func (c *checker) switchOn(s *ast.SwitchStmt) {
	if s.Tag == nil || !c.isErrorInterface(s.Tag) {
		return
	}

	for _, stmt := range s.Body.List {
		clause := stmt.(*ast.CaseClause)

		if slices.ContainsFunc(clause.List, func(e ast.Expr) bool {
			return !c.pass.TypesInfo.Types[e].IsNil() && !c.unwrapped(s.Tag, e)
		}) {
			c.report(clause.Pos(), switchMsg, c.switchFix(s))

			return
		}
	}
}

func (c *checker) assertion(a *ast.TypeAssertExpr) {
	if a.Type == nil || !c.isErrorInterface(a.X) {
		return
	}

	if t := c.pass.TypesInfo.TypeOf(a.Type); t != nil && types.Implements(t, errorIfc) {
		c.report(a.Pos(), assertMsg, c.assertionFixes[a])
	}
}

func (c *checker) typeSwitch(s *ast.TypeSwitchStmt) {
	var x ast.Expr

	switch a := s.Assign.(type) {
	case *ast.ExprStmt:
		x = a.X
	case *ast.AssignStmt:
		x = a.Rhs[0]
	}

	if assert, ok := x.(*ast.TypeAssertExpr); ok && c.isErrorInterface(assert.X) {
		c.pass.Reportf(assert.Pos(), typesMsg)
	}
}

// errorf reports the first error that a call of fmt.Errorf formats without %w.
func (c *checker) errorf(call *ast.CallExpr) {
	info := c.pass.TypesInfo

	fn, ok := typeutil.Callee(info, call).(*types.Func)
	if !ok || fn.FullName() != "fmt.Errorf" || call.Ellipsis.IsValid() || len(call.Args) < 2 {
		return
	}

	format := info.Types[call.Args[0]].Value
	if format == nil || format.Kind() != constant.String {
		return
	}

	for _, v := range verbs(constant.StringVal(format)) {
		if v.verb == 'w' || v.verb == 'T' || v.arg >= len(call.Args)-1 {
			continue
		}

		arg := call.Args[v.arg+1]
		if t := info.TypeOf(arg); t != nil && types.Implements(types.Unalias(t), errorIfc) {
			c.pass.Reportf(arg.Pos(), "non-wrapping format verb for fmt.Errorf, use %%w")

			return
		}
	}
}

type verb struct {
	verb rune
	arg  int // index among the arguments after the format
}

// verbs returns the verbs of a format string with the argument each one takes.
func verbs(format string) []verb {
	var found []verb

	arg := 0

	for {
		_, rest, ok := strings.Cut(format, "%")
		if !ok {
			return found
		}

		// Flags, width, precision and argument indexes come before the verb.
		for rest != "" && strings.IndexByte("+-# 0123456789.*[", rest[0]) >= 0 {
			switch rest[0] {
			case '*':
				arg++
			case '[':
				index, after, _ := strings.Cut(rest[1:], "]")
				if n, err := strconv.Atoi(index); err == nil && n > 0 {
					arg = n - 1
				}

				rest = "]" + after
			}

			rest = rest[1:]
		}

		r, size := utf8.DecodeRuneInString(rest)
		format = rest[size:]

		if size > 0 && r != '%' {
			found = append(found, verb{r, arg})
			arg++
		}
	}
}
