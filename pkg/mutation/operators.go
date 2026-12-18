package mutation

import (
	"errors"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/go/ast/inspector"

	"github.com/mamaar/gorefactor/pkg/analyzers/srctext"
	"github.com/mamaar/gorefactor/pkg/types"
)

// candidate is a mutant not yet known to type-check.
type candidate struct {
	Mutant

	file *types.File
	decl *ast.FuncDecl
}

// mutator proposes the mutants of one function declaration.
type mutator struct {
	fset  *token.FileSet
	pkg   *types.Package
	file  *types.File
	decl  *ast.FuncDecl
	found []*candidate
}

func candidatesIn(fset *token.FileSet, pkg *types.Package, file *types.File) []*candidate {
	var found []*candidate

	for decl := range inspector.New([]*ast.File{file.AST}).Root().Preorder((*ast.FuncDecl)(nil)) {
		fn := decl.Node().(*ast.FuncDecl)
		if fn.Body == nil {
			continue
		}

		m := &mutator{fset: fset, pkg: pkg, file: file, decl: fn}
		for cur := range decl.ChildAt(edge.FuncDecl_Body, -1).Preorder() {
			m.visit(cur)
		}

		found = append(found, m.found...)
	}

	return found
}

func (m *mutator) visit(cur inspector.Cursor) {
	switch n := cur.Node().(type) {
	case *ast.BinaryExpr:
		m.binary(cur, n)
	case *ast.IfStmt:
		m.condition(n.Cond)
		m.errorCheck(n)
	case *ast.ForStmt:
		m.condition(n.Cond)
	case *ast.ReturnStmt:
		m.zeroReturns(cur, n)
	case *ast.AssignStmt:
		m.arithmeticStatement(cur, n, n.Tok, n.TokPos)
	case *ast.IncDecStmt:
		m.arithmeticStatement(cur, n, n.Tok, n.TokPos)
	}

	if inList(cur) && m.deletable(cur.Node()) && !m.isWholeErrorCheck(cur) {
		m.add(DeleteStatement, cur.Node(), "")
	}
}

func (m *mutator) text(n ast.Node) string {
	return srctext.NodeText(m.fset, m.file.OriginalContent, n)
}

func (m *mutator) add(op Operator, n ast.Node, mutated string) *candidate {
	pos := m.fset.PositionFor(n.Pos(), false)

	name := m.decl.Name.Name

	recv := m.pkg.TypesInfo.Defs[m.decl.Name].(*gotypes.Func).Signature().Recv()
	if recv != nil {
		t := gotypes.Unalias(recv.Type())

		ptr, ok := t.(*gotypes.Pointer)
		if ok {
			t = gotypes.Unalias(ptr.Elem())
		}

		name = t.(*gotypes.Named).Obj().Name() + "." + name
	}

	c := &candidate{
		file: m.file, decl: m.decl,
		Func: name, Operator: op, Line: pos.Line, Column: pos.Column,
		Start: pos.Offset, End: m.fset.PositionFor(n.End(), false).Offset,
		Original: m.text(n), Mutated: mutated,
	}
	m.found = append(m.found, c)

	return c
}

// replaceToken returns the text of n with the operator from, at pos, made to.
func (m *mutator) replaceToken(n ast.Node, pos token.Pos, from, to token.Token) string {
	text := m.text(n)
	at := int(pos - n.Pos())
	rest := text[at+len(from.String()):]

	// Keep the new operator from joining with a sign or & that follows it.
	if rest != "" && strings.ContainsRune("+-&", rune(rest[0])) {
		rest = " " + rest
	}

	return text[:at] + to.String() + rest
}

var flipped = map[token.Token]token.Token{
	token.LSS: token.LEQ, token.LEQ: token.LSS,
	token.GTR: token.GEQ, token.GEQ: token.GTR,
	token.EQL: token.NEQ, token.NEQ: token.EQL,
}

var arithmetic = map[token.Token]token.Token{
	token.ADD: token.SUB, token.SUB: token.ADD,
	token.ADD_ASSIGN: token.SUB_ASSIGN, token.SUB_ASSIGN: token.ADD_ASSIGN,
	token.INC: token.DEC, token.DEC: token.INC,
}

func (m *mutator) binary(cur inspector.Cursor, n *ast.BinaryExpr) {
	if m.pkg.TypesInfo.Types[n].Value != nil {
		return // a constant, which no switch at run time can change
	}

	switch {
	case flipped[n.Op] != 0:
		m.add(FlipComparison, n, m.replaceToken(n, n.OpPos, n.Op, flipped[n.Op]))
	case n.Op == token.LAND:
		mutated := m.replaceToken(n, n.OpPos, token.LAND, token.LOR)

		parent, ok := cur.Parent().Node().(*ast.BinaryExpr)
		if ok && parent.Op == token.LAND {
			mutated = "(" + mutated + ")"
		}

		m.add(SwapLogical, n, mutated)
	case n.Op == token.LOR:
		m.add(SwapLogical, n, m.conjoined(n))
	case arithmetic[n.Op] != 0:
		c := m.add(SwapArithmetic, n, m.replaceToken(n, n.OpPos, n.Op, arithmetic[n.Op]))
		c.operator = int(n.OpPos - n.Pos())

		basic, ok := m.pkg.TypesInfo.TypeOf(n).(*gotypes.Basic)
		if ok {
			c.basic = basic.Name()
		}
	}
}

// conjoined returns the disjunction n as a conjunction. The operands that are
// disjunctions themselves need parentheses, or they would group differently.
func (m *mutator) conjoined(n *ast.BinaryExpr) string {
	text := m.replaceToken(n, n.OpPos, token.LOR, token.LAND)

	x, ok := n.X.(*ast.BinaryExpr)
	if !ok || x.Op != token.LOR {
		return text
	}

	end := int(x.End() - n.Pos())

	return "(" + text[:end] + ")" + text[end:]
}

func (m *mutator) condition(cond ast.Expr) {
	if cond == nil || m.pkg.TypesInfo.Types[cond].Value != nil {
		return
	}

	switch c := cond.(type) {
	case *ast.BinaryExpr:
		if c.Op != token.EQL && c.Op != token.NEQ { // flipping those negates them
			m.add(NegateCondition, cond, "!("+m.text(cond)+")")
		}
	case *ast.UnaryExpr:
		if c.Op == token.NOT {
			m.add(NegateCondition, cond, m.text(c.X))
		} else {
			m.add(NegateCondition, cond, "!("+m.text(cond)+")") // a receive
		}
	default:
		m.add(NegateCondition, cond, "!"+m.text(cond))
	}
}

// errorCheck empties the body of if err != nil.
func (m *mutator) errorCheck(n *ast.IfStmt) {
	if !m.isErrorCheck(n) {
		return
	}

	start := int(n.Body.Pos() - n.Pos())
	end := int(n.Body.End() - n.Pos())
	text := m.text(n)

	m.add(DropErrorCheck, n, text[:start]+"{}"+text[end:])
}

func (m *mutator) isErrorCheck(n *ast.IfStmt) bool {
	cond, ok := n.Cond.(*ast.BinaryExpr)
	if !ok || cond.Op != token.NEQ || len(n.Body.List) == 0 || !m.pkg.TypesInfo.Types[cond.Y].IsNil() {
		return false
	}

	return gotypes.Identical(m.pkg.TypesInfo.TypeOf(cond.X), gotypes.Universe.Lookup("error").Type())
}

// zeroReturns proposes a zero value for each result that is not one already,
// or for all of them when a single call returns them.
func (m *mutator) zeroReturns(cur inspector.Cursor, n *ast.ReturnStmt) {
	results := m.results(cur)

	if len(n.Results) == 1 && results.Len() > 1 {
		zeros := make([]string, results.Len())

		for i := range zeros {
			var ok bool

			zeros[i], ok = m.zero(results.At(i).Type())
			if !ok {
				return
			}
		}

		m.add(ZeroReturn, n, "return "+strings.Join(zeros, ", "))

		return
	}

	text := m.text(n)

	for i, result := range n.Results {
		zero, ok := m.zero(results.At(i).Type())
		if !ok || srctext.IsZeroExpr(m.pkg.TypesInfo, result) {
			continue
		}

		m.add(ZeroReturn, n, text[:result.Pos()-n.Pos()]+zero+text[result.End()-n.Pos():])
	}
}

// results returns the results of the function or closure around cur.
func (m *mutator) results(cur inspector.Cursor) *gotypes.Tuple {
	for fn := range cur.Enclosing((*ast.FuncLit)(nil)) {
		return m.pkg.TypesInfo.TypeOf(fn.Node().(*ast.FuncLit)).(*gotypes.Signature).Results()
	}

	return m.pkg.TypesInfo.Defs[m.decl.Name].(*gotypes.Func).Signature().Results()
}

var errNotImported = errors.New("the file does not import the package of the type")

// zero returns the zero value of t as the file can spell it.
func (m *mutator) zero(t gotypes.Type) (string, bool) {
	s, err := srctext.ZeroExpr(t, func(t gotypes.Type) (string, error) {
		var err error

		s := gotypes.TypeString(t, func(p *gotypes.Package) string {
			if p == m.pkg.TypesPkg {
				return ""
			}

			name, ok := m.importName(p)
			if !ok {
				err = errNotImported
			}

			return name
		})

		return s, err
	})

	return s, err == nil
}

func (m *mutator) importName(p *gotypes.Package) (string, bool) {
	for _, spec := range m.file.AST.Imports {
		obj := m.pkg.TypesInfo.Implicits[spec]
		if spec.Name != nil {
			obj = m.pkg.TypesInfo.Defs[spec.Name]
		}

		name, ok := obj.(*gotypes.PkgName)
		if ok && name.Imported().Path() == p.Path() {
			return name.Name(), true
		}
	}

	return "", false
}

// arithmeticStatement swaps += with -= and ++ with --. The step of a for loop
// is left alone: counting the wrong way only makes it run on.
func (m *mutator) arithmeticStatement(cur inspector.Cursor, n ast.Stmt, tok token.Token, pos token.Pos) {
	if arithmetic[tok] != 0 && inList(cur) {
		m.add(SwapArithmetic, n, m.replaceToken(n, pos, tok, arithmetic[tok]))
	}
}

// inList reports whether cur is one of the statements of a block or a case.
func inList(cur inspector.Cursor) bool {
	kind, _ := cur.ParentEdge()
	return kind == edge.BlockStmt_List || kind == edge.CaseClause_Body || kind == edge.CommClause_Body
}

// isWholeErrorCheck reports whether cur is all that an error check does, so
// that deleting it and dropping the check are the same.
func (m *mutator) isWholeErrorCheck(cur inspector.Cursor) bool {
	check, ok := cur.Parent().Parent().Node().(*ast.IfStmt)
	return ok && check.Body == cur.Parent().Node() && len(check.Body.List) == 1 && m.isErrorCheck(check)
}

// deletable reports whether n does something and can be left out. Deleting a
// declaration or a return rarely compiles.
func (m *mutator) deletable(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.ExprStmt, *ast.SendStmt, *ast.IncDecStmt, *ast.DeferStmt, *ast.GoStmt:
		return true
	case *ast.BranchStmt:
		return n.Tok != token.FALLTHROUGH // cannot be put behind a switch
	case *ast.AssignStmt:
		return n.Tok != token.DEFINE && (!onlyBlank(n.Lhs) || slices.ContainsFunc(n.Rhs, m.calls))
	}

	return false
}

func onlyBlank(exprs []ast.Expr) bool {
	return !slices.ContainsFunc(exprs, func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return !ok || id.Name != "_"
	})
}

// calls reports whether e is a call of a function, not a builtin or a conversion.
func (m *mutator) calls(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}

	fun := m.pkg.TypesInfo.Types[call.Fun]

	return !fun.IsBuiltin() && !fun.IsType()
}
