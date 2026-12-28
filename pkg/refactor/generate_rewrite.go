package refactor

import (
	"bytes"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/mamaar/gorefactor/pkg/types"
)

// Rewriter returns the changes that rewrite the code between the offsets from
// and to of the file at path, or none where that cannot be done without losing
// anything. It reads the syntax alone.
type Rewriter func(fset *token.FileSet, file *ast.File, path string, content []byte, from, to int) []types.Change

// Rewrite plans the changes that rewrite returns for the offsets from and to of
// the file at path.
func (e *DefaultEngine) Rewrite(ws *types.Workspace, path string, from, to int, rewrite Rewriter) (*types.RefactoringPlan, error) {
	file, _, err := ws.FindFile(path)
	if err != nil {
		return nil, err
	}

	g := e.generator(ws)
	g.changes = rewrite(ws.FileSet, file.AST, path, file.OriginalContent, from, to)

	return g.plan("rewriting the code")
}

// InvertIf negates the condition of the innermost if statement at offset of the
// file at path and swaps its block with its else block.
func (e *DefaultEngine) InvertIf(ws *types.Workspace, path string, offset int) (*types.RefactoringPlan, error) {
	g := e.generator(ws)

	ev, found, err := g.at(path, offset)
	if err != nil {
		return nil, err
	}

	for _, c := range slices.Backward(found) {
		s, ok := c.Node().(*ast.IfStmt)
		if ok {
			return g.invert(ev, s)
		}
	}

	return nil, refuseGenerating("there is no if statement here")
}

func (g *generator) invert(ev *evaluator, s *ast.IfStmt) (*types.RefactoringPlan, error) {
	block, ok := s.Else.(*ast.BlockStmt)
	if !ok {
		return nil, refuseGenerating("the if statement has no else block")
	}

	if CommentsIn(g.ws.FileSet, ev.file.AST, g.offset(s.Cond.Pos()), g.offset(s.Cond.End())) {
		return nil, refuseGenerating("a comment in the condition would be lost")
	}

	text := func(n ast.Node) string { return g.text(ev.file, n) }

	g.changes = append(g.changes,
		g.replacement(ev.file, s.Cond, negated(text, ev.info, s.Cond), "Negate the condition"),
		g.replacement(ev.file, s.Body, text(block), "Swap the blocks"),
		g.replacement(ev.file, block, text(s.Body), "Swap the blocks"),
	)

	return g.plan("inverting the if statement")
}

func (g *generator) text(file *types.File, n ast.Node) string {
	return string(file.OriginalContent[g.offset(n.Pos()):g.offset(n.End())])
}

func (g *generator) replacement(file *types.File, n ast.Node, newText, what string) types.Change {
	start, end := g.offset(n.Pos()), g.offset(n.End())

	return types.Change{
		File: file.Path, Start: start, End: end, OldText: string(file.OriginalContent[start:end]),
		NewText: newText, Description: what,
	}
}

// negated returns the source of the negation of cond. Comparisons are turned
// around where that is exact, and and or are turned around with their operands,
// which keeps the order in which they are evaluated.
func negated(text func(ast.Node) string, info *gotypes.Info, cond ast.Expr) string {
	switch e := cond.(type) {
	case *ast.ParenExpr:
		return "(" + negated(text, info, e.X) + ")"
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			return text(e.X)
		}
	case *ast.BinaryExpr:
		return negatedBinary(text, info, e)
	}

	if primary(cond) {
		return "!" + text(cond)
	}

	return "!(" + text(cond) + ")"
}

var flipped = map[token.Token]token.Token{
	token.EQL: token.NEQ, token.NEQ: token.EQL,
	token.LSS: token.GEQ, token.GEQ: token.LSS,
	token.LEQ: token.GTR, token.GTR: token.LEQ,
}

func negatedBinary(text func(ast.Node) string, info *gotypes.Info, e *ast.BinaryExpr) string {
	if e.Op == token.LAND || e.Op == token.LOR {
		dual := token.LAND
		if e.Op == token.LAND {
			dual = token.LOR
		}

		return negatedOperand(text, info, e.X) + " " + dual.String() + " " + negatedOperand(text, info, e.Y)
	}

	// NaN makes < and >= both false, so for floats the negation of < is not >=.
	exact := e.Op == token.EQL || e.Op == token.NEQ || ordered(info, e.X) && ordered(info, e.Y)

	if op, ok := flipped[e.Op]; ok && exact {
		return text(e.X) + " " + op.String() + " " + text(e.Y)
	}

	return "!(" + text(e) + ")"
}

// negatedOperand is negated, in parentheses when it is an and or an or, so that
// it groups as it did under its own operator.
func negatedOperand(text func(ast.Node) string, info *gotypes.Info, x ast.Expr) string {
	n := negated(text, info, x)

	if b, ok := x.(*ast.BinaryExpr); ok && (b.Op == token.LAND || b.Op == token.LOR) {
		return "(" + n + ")"
	}

	return n
}

// ordered reports whether the values of e are ordered exactly: integers and
// strings are, floats are not.
func ordered(info *gotypes.Info, e ast.Expr) bool {
	// Code that does not type-check has expressions without a type.
	t := info.TypeOf(e)
	if t == nil {
		return false
	}

	basic, ok := t.Underlying().(*gotypes.Basic)

	return ok && basic.Info()&(gotypes.IsInteger|gotypes.IsString) != 0
}

// primary reports whether e needs no parentheses after a !.
func primary(e ast.Expr) bool {
	switch e.(type) {
	case *ast.Ident, *ast.CallExpr, *ast.SelectorExpr, *ast.IndexExpr:
		return true
	}

	return false
}

// CommentsIn reports whether a comment of file lies between the offsets from and to.
func CommentsIn(fset *token.FileSet, file *ast.File, from, to int) bool {
	return slices.ContainsFunc(file.Comments, func(g *ast.CommentGroup) bool {
		return fset.Position(g.Pos()).Offset < to && from < fset.Position(g.End()).Offset
	})
}

// SplitLinesChanges puts each item of the list at the selection on a line of its
// own, where the list is on one line and has two items or more.
func SplitLinesChanges(fset *token.FileSet, file *ast.File, path string, content []byte, from, to int) []types.Change {
	l, ok := listAt(fset, file, from, to)
	if !ok || len(l.items) < 2 {
		return nil
	}

	open, closing := fset.Position(l.open).Offset, fset.Position(l.close).Offset
	if bytes.IndexByte(content[open:closing], '\n') >= 0 || CommentsIn(fset, file, open, closing+1) {
		return nil
	}

	line := content[bytes.LastIndexByte(content[:open], '\n')+1:]
	indent := string(line[:len(line)-len(bytes.TrimLeft(line, " \t"))])

	var b strings.Builder

	b.WriteString(string(content[open]) + "\n")

	for _, item := range l.items {
		b.WriteString(indent + "\t" + textOf(fset, content, item) + ",\n")
	}

	b.WriteString(indent + string(content[closing]))

	return []types.Change{{
		File: path, Start: open, End: closing + 1, OldText: string(content[open : closing+1]),
		NewText: b.String(), Description: "Split lines",
	}}
}

// JoinLinesChanges writes the items of the list at the selection on one line,
// where the list is laid out over lines and has an item.
func JoinLinesChanges(fset *token.FileSet, file *ast.File, path string, content []byte, from, to int) []types.Change {
	l, ok := listAt(fset, file, from, to)
	if !ok || len(l.items) == 0 {
		return nil
	}

	open, closing := fset.Position(l.open).Offset, fset.Position(l.close).Offset
	if !spreads(fset, content, l) || CommentsIn(fset, file, open, closing+1) {
		return nil
	}

	texts := make([]string, len(l.items))
	for i, item := range l.items {
		texts[i] = textOf(fset, content, item)
	}

	return []types.Change{{
		File: path, Start: open, End: closing + 1, OldText: string(content[open : closing+1]),
		NewText: string(content[open]) + strings.Join(texts, ", ") + string(content[closing]), Description: "Join lines",
	}}
}

// spreads reports whether a line break lies between the brackets of l, or between its items.
func spreads(fset *token.FileSet, content []byte, l list) bool {
	at := fset.Position(l.open).Offset

	for _, item := range l.items {
		if bytes.IndexByte(content[at:fset.Position(item.Pos()).Offset], '\n') >= 0 {
			return true
		}

		at = fset.Position(item.End()).Offset
	}

	return bytes.IndexByte(content[at:fset.Position(l.close).Offset], '\n') >= 0
}

// ChangeQuoteChanges writes the string literal at the selection in backquotes,
// or in quotes when it is raw. A string a raw literal cannot hold is left alone.
func ChangeQuoteChanges(fset *token.FileSet, file *ast.File, path string, content []byte, from, to int) []types.Change {
	lit := stringAt(fset, file, from, to)
	if lit == nil {
		return nil
	}

	value, err := strconv.Unquote(lit.Value)
	if err != nil {
		return nil
	}

	var newText string

	switch {
	case lit.Value[0] == '`':
		newText = strconv.Quote(value)
	// A raw literal writes each character as it is, which has to be seen.
	case utf8.ValidString(value) && !strings.ContainsRune(value, '`') && !strings.ContainsFunc(value, hidden):
		newText = "`" + value + "`"
	default:
		return nil
	}

	start, end := fset.Position(lit.Pos()).Offset, fset.Position(lit.End()).Offset

	return []types.Change{{
		File: path, Start: start, End: end, OldText: string(content[start:end]),
		NewText: newText, Description: "Change the quotes of the string",
	}}
}

func hidden(r rune) bool { return r != '\n' && r != '\t' && !strconv.IsPrint(r) }

// stringAt returns the string literal that holds the offsets from and to, unless it is an import path.
func stringAt(fset *token.FileSet, file *ast.File, from, to int) *ast.BasicLit {
	var found *ast.BasicLit

	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil || !holds(fset, n, from, to) {
			return false
		}

		lit, ok := n.(*ast.BasicLit)
		if ok && lit.Kind == token.STRING {
			found = lit
		}

		_, importPath := n.(*ast.ImportSpec)

		return !importPath
	})

	return found
}

// list is a bracketed list of arguments, elements, parameters or results.
type list struct {
	open, close token.Pos
	items       []ast.Node
}

// listAt returns the innermost list whose brackets hold the offsets from and to.
func listAt(fset *token.FileSet, file *ast.File, from, to int) (list, bool) {
	var found list

	var ok bool

	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil || !holds(fset, n, from, to) {
			return false
		}

		for _, l := range listsOf(n) {
			if fset.Position(l.open).Offset < from && to <= fset.Position(l.close).Offset {
				found, ok = l, true
			}
		}

		return true
	})

	return found, ok
}

// holds reports whether the source of n covers the offsets from and to.
func holds(fset *token.FileSet, n ast.Node, from, to int) bool {
	return fset.Position(n.Pos()).Offset <= from && to <= fset.Position(n.End()).Offset
}

// listsOf returns the lists that n brackets: arguments, elements, parameters and results.
func listsOf(n ast.Node) []list {
	switch n := n.(type) {
	case *ast.CallExpr:
		if n.Ellipsis.IsValid() {
			return nil
		}

		return []list{{n.Lparen, n.Rparen, nodes(n.Args)}}
	case *ast.CompositeLit:
		return []list{{n.Lbrace, n.Rbrace, nodes(n.Elts)}}
	case *ast.FuncType:
		lists := []list{fieldList(n.Params)}
		if n.Results != nil && n.Results.Opening.IsValid() {
			lists = append(lists, fieldList(n.Results))
		}

		return lists
	}

	return nil
}

func fieldList(f *ast.FieldList) list {
	return list{f.Opening, f.Closing, nodes(f.List)}
}

func nodes[T ast.Node](items []T) []ast.Node {
	out := make([]ast.Node, len(items))
	for i, item := range items {
		out[i] = item
	}

	return out
}

// textOf returns the source of n in content.
func textOf(fset *token.FileSet, content []byte, n ast.Node) string {
	return string(content[fset.Position(n.Pos()).Offset:fset.Position(n.End()).Offset])
}
