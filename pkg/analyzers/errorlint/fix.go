package errorlint

import (
	"go/ast"
	"go/token"
	"go/types"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// report reports a finding with the edits that fix it, if there are any.
func (c *checker) report(pos token.Pos, message string, edits []analysis.TextEdit) {
	d := analysis.Diagnostic{Pos: pos, Message: message}
	if edits != nil {
		d.SuggestedFixes = []analysis.SuggestedFix{{Message: "Look through wrapped errors", TextEdits: edits}}
	}

	c.pass.Report(d)
}

// comparisonFix returns the edits that turn cmp into a call of errors.Is. There
// are none unless exactly one side is a sentinel: errors.Is unwraps only its
// first argument.
func (c *checker) comparisonFix(cmp *ast.BinaryExpr) []analysis.TextEdit {
	info := c.pass.TypesInfo

	err, target := cmp.X, cmp.Y
	if isSentinel(info, err) {
		err, target = target, err
	}

	if isSentinel(info, err) || !isSentinel(info, target) || !isError(info, err) || !isError(info, target) {
		return nil
	}

	// A comparison takes a named boolean type from where it is used, a call does not.
	_, ok := types.Unalias(info.TypeOf(cmp)).(*types.Basic)
	if !ok {
		return nil
	}

	// Anything but the operator between the operands is a comment.
	if strings.TrimSpace(c.text(cmp.X.End(), cmp.Y.Pos())) != cmp.Op.String() {
		return nil
	}

	pkg, edits, ok := c.errorsPackage(cmp.Pos())
	if !ok {
		return nil
	}

	call := c.isCall(pkg, err, target)
	if cmp.Op == token.NEQ {
		call = "!" + call
	}

	return append(edits, analysis.TextEdit{Pos: cmp.Pos(), End: cmp.End(), NewText: []byte(call)})
}

// switchFix returns the edits that drop the tag of s and give each case its own
// condition. There are none unless the tag is a variable and every case is nil
// or a sentinel, which can be evaluated any number of times.
func (c *checker) switchFix(s *ast.SwitchStmt) []analysis.TextEdit {
	info := c.pass.TypesInfo

	_, ok := ast.Unparen(s.Tag).(*ast.Ident)
	if !ok {
		return nil
	}

	pkg, edits, ok := c.errorsPackage(s.Body.Pos())
	if !ok {
		return nil
	}

	tagEnd := s.Tag.End()
	if strings.TrimSpace(c.text(tagEnd, s.Body.Lbrace)) == "" {
		tagEnd = s.Body.Lbrace
	}

	edits = append(edits, analysis.TextEdit{Pos: s.Tag.Pos(), End: tagEnd})

	for _, stmt := range s.Body.List {
		for _, e := range stmt.(*ast.CaseClause).List {
			cond := c.isCall(pkg, s.Tag, e)

			switch {
			case info.Types[e].IsNil():
				cond = c.exprText(s.Tag) + " == nil"
			case !isSentinel(info, e) || !isError(info, e):
				return nil
			}

			edits = append(edits, analysis.TextEdit{Pos: e.Pos(), End: e.End(), NewText: []byte(cond)})
		}
	}

	return edits
}

// findAssertionFixes records the fix of each assertion in stmts of the form
//
//	v, ok := err.(T)
//	if ok {
//
// where the condition evaluates ok first and nothing else reads it.
func (c *checker) findAssertionFixes(stmts []ast.Stmt) {
	for i := range len(stmts) - 1 {
		assign, ok := stmts[i].(*ast.AssignStmt)
		if !ok || assign.Tok != token.DEFINE || len(assign.Lhs) != 2 || len(assign.Rhs) != 1 {
			continue
		}

		assert, ok := ast.Unparen(assign.Rhs[0]).(*ast.TypeAssertExpr)
		if !ok {
			continue
		}

		next, ok := stmts[i+1].(*ast.IfStmt)
		if !ok || next.Init != nil {
			continue
		}

		edits := c.assertionFix(assign, assert, firstEvaluated(next.Cond))
		if edits != nil {
			c.assertionFixes[assert] = edits
		}
	}
}

func (c *checker) assertionFix(assign *ast.AssignStmt, assert *ast.TypeAssertExpr, cond *ast.Ident) []analysis.TextEdit {
	info := c.pass.TypesInfo
	value, okVar := assign.Lhs[0].(*ast.Ident), info.Defs[assign.Lhs[1].(*ast.Ident)]

	if value.Name == "_" || info.Defs[value] == nil || okVar == nil || cond == nil || info.Uses[cond] != okVar || c.uses[okVar] != 1 {
		return nil
	}

	// The new variable must not hide what the asserted expression names.
	hidden := false

	ast.Inspect(assert.X, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		hidden = hidden || ok && id.Name == value.Name

		return true
	})

	pkg, edits, ok := c.errorsPackage(cond.Pos())
	if hidden || !ok {
		return nil
	}

	return append(edits,
		analysis.TextEdit{Pos: assign.Pos(), End: assign.End(), NewText: []byte("var " + value.Name + " " + c.exprText(assert.Type))},
		analysis.TextEdit{Pos: cond.Pos(), End: cond.End(), NewText: []byte(pkg + ".As(" + c.exprText(assert.X) + ", &" + value.Name + ")")},
	)
}

// firstEvaluated returns the variable that cond reads before anything else, or nil.
func firstEvaluated(cond ast.Expr) *ast.Ident {
	for {
		switch e := cond.(type) {
		case *ast.Ident:
			return e
		case *ast.ParenExpr:
			cond = e.X
		case *ast.UnaryExpr:
			cond = e.X
		case *ast.BinaryExpr:
			if e.Op != token.LAND && e.Op != token.LOR {
				return nil
			}

			cond = e.X
		default:
			return nil
		}
	}
}

// errorsPackage returns the name of the errors package at pos and the edits that
// import it, if the file does not. ok is false if something else has the name.
func (c *checker) errorsPackage(pos token.Pos) (name string, edits []analysis.TextEdit, ok bool) {
	info := c.pass.TypesInfo
	scope := info.Scopes[c.file].Innermost(pos)

	for _, spec := range c.file.Imports {
		pkg := info.PkgNameOf(spec)
		if pkg == nil || pkg.Imported().Path() != "errors" || pkg.Name() == "." || pkg.Name() == "_" {
			continue
		}

		_, found := scope.LookupParent(pkg.Name(), pos)

		return pkg.Name(), nil, found == pkg
	}

	_, taken := scope.LookupParent("errors", pos)
	if taken != nil {
		return "", nil, false
	}

	return "errors", c.importErrors(), true
}

// importErrors returns the edits that import errors into the file, as part of
// its first import declaration where that can hold it.
func (c *checker) importErrors() []analysis.TextEdit {
	insert := func(pos token.Pos, text string) analysis.TextEdit {
		return analysis.TextEdit{Pos: pos, End: pos, NewText: []byte(text)}
	}

	if len(c.file.Imports) == 0 {
		return []analysis.TextEdit{insert(c.file.Name.End(), "\n\nimport \"errors\"")}
	}

	// Imports come before all other declarations.
	decl := c.file.Decls[0].(*ast.GenDecl)
	if len(decl.Specs) == 0 {
		return []analysis.TextEdit{insert(c.file.Name.End(), "\n\nimport \"errors\"")}
	}

	first := decl.Specs[0].(*ast.ImportSpec)

	if decl.Lparen.IsValid() {
		pos := first.Pos()
		if first.Doc != nil {
			pos = first.Doc.Pos()
		}

		separator := "\n\t"

		path, err := strconv.Unquote(first.Path.Value)
		if err == nil && !inStandardLibrary(path) {
			separator = "\n\n\t"
		}

		return []analysis.TextEdit{insert(pos, `"errors"`+separator)}
	}

	// An import of "C" has to stay alone below its preamble.
	if len(c.file.Imports) > 1 || first.Path.Value == `"C"` {
		pos := decl.Pos()
		if decl.Doc != nil {
			pos = decl.Doc.Pos()
		}

		return []analysis.TextEdit{insert(pos, "import \"errors\"\n")}
	}

	return []analysis.TextEdit{insert(first.Pos(), "(\n\t\"errors\"\n\t"), insert(first.End(), "\n)")}
}

// inStandardLibrary goes by the first element of path, which has a dot in the
// path of a module that can be downloaded.
func inStandardLibrary(path string) bool {
	first, _, _ := strings.Cut(path, "/")

	return !strings.Contains(first, ".")
}

func isError(info *types.Info, e ast.Expr) bool {
	t := info.TypeOf(e)

	return t != nil && types.Implements(t, errorIfc)
}

func (c *checker) isCall(pkg string, err, target ast.Expr) string {
	return pkg + ".Is(" + c.exprText(err) + ", " + c.exprText(target) + ")"
}

func (c *checker) exprText(e ast.Expr) string {
	e = ast.Unparen(e)

	return c.text(e.Pos(), e.End())
}

func (c *checker) text(from, to token.Pos) string {
	file := c.pass.Fset.File(from)

	return string(c.content[file.Offset(from):file.Offset(to)])
}
