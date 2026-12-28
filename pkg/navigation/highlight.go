package navigation

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// HighlightKind says what a highlighted name does.
type HighlightKind int

const (
	TextHighlight HighlightKind = iota + 1
	ReadHighlight
	WriteHighlight
)

// Highlight is a range of the file asked about that goes with the place in it.
type Highlight struct {
	Offset, End int
	Kind        HighlightKind
}

// Highlights returns what goes with offset in the file at path: the other names
// of what is named there, the exits of the function at a func, return or result,
// or the branches of the loop or switch at its keyword.
func (s *Snapshot) Highlights(ctx context.Context, path string, offset int) ([]Highlight, error) {
	src, done, err := s.n.source(ctx, path)
	if errors.Is(err, ErrNotIncluded) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("snapshot highlights: %w", err)
	}

	defer done()

	h := highlighter{source: src, tok: src.fset.File(src.file.FileStart), found: make(map[[2]int]HighlightKind)}

	stack := src.nodesAt(h.tok.Pos(offset))
	if len(stack) == 0 {
		return nil, nil
	}

	// What goes with a verb comes first: it says which is written and read.
	for _, n := range stack {
		call, ok := n.(*ast.CallExpr)
		if ok {
			h.format(call, h.tok.Pos(offset))
		}
	}

	h.at(stack)

	out := make([]Highlight, 0, len(h.found))
	for at, kind := range h.found {
		out = append(out, Highlight{Offset: at[0], End: at[1], Kind: kind})
	}

	slices.SortFunc(out, func(a, b Highlight) int { return cmp.Or(cmp.Compare(a.Offset, b.Offset), cmp.Compare(a.End, b.End)) })

	return out, ctx.Err()
}

// format highlights, in a call as fmt.Printf is one, the verb and the argument
// that go together where pos is in either.
func (h *highlighter) format(call *ast.CallExpr, pos token.Pos) {
	lit := h.formatOf(call)
	if lit == nil {
		return
	}

	uses := verbUses(lit.Value, slices.Index(call.Args, ast.Expr(lit))+1)
	chosen := make(map[int]bool)

	for _, u := range uses {
		from, to := lit.Pos()+token.Pos(u.from), lit.Pos()+token.Pos(u.to)
		inArg := u.arg < len(call.Args) && call.Args[u.arg].Pos() <= pos && pos <= call.Args[u.arg].End()

		if from <= pos && pos < to || inArg {
			chosen[u.arg] = true
		}
	}

	// Every verb of an argument goes with it.
	for _, u := range uses {
		if !chosen[u.arg] {
			continue
		}

		h.add(lit.Pos()+token.Pos(u.from), lit.Pos()+token.Pos(u.to), WriteHighlight)

		if u.arg < len(call.Args) {
			h.node(call.Args[u.arg], ReadHighlight)
		}
	}
}

// formatOf returns the format of a call of a variadic function: the literal
// that comes before its variadic parameter.
func (s *source) formatOf(call *ast.CallExpr) *ast.BasicLit {
	t := s.info.Types[call.Fun].Type
	if t == nil {
		return nil
	}

	sig, ok := t.Underlying().(*gotypes.Signature)
	if !ok || !sig.Variadic() {
		return nil
	}

	i := sig.Params().Len() - 2
	if i < 0 || i >= len(call.Args) {
		return nil
	}

	lit, ok := call.Args[i].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING || !strings.Contains(lit.Value, "%") {
		return nil
	}

	return lit
}

// verb is a directive of a format: its flags, then width, precision and verb,
// each with the argument it may name.
var verb = regexp.MustCompile(`%[-+ #0]*((?:\[(\d+)\])?(?:(\*)|\d+))?(?:\.((?:\[(\d+)\])?(?:(\*)|\d*)))?(?:\[(\d+)\])?([a-zA-Z%])`)

// verbUse is a range of a format and the argument it takes.
type verbUse struct{ from, to, arg int }

// verbUses returns what of format takes which argument, the first one being at
// first. A width or precision of * takes its own, and then the verb is its
// letter alone.
func verbUses(format string, first int) []verbUse {
	var out []verbUse

	next := first

	for _, m := range verb.FindAllStringSubmatchIndex(format, -1) {
		letter := m[16]
		if format[letter] == '%' {
			continue
		}

		named := func(group int) {
			if m[2*group] >= 0 {
				n, err := strconv.Atoi(format[m[2*group]:m[2*group+1]])
				if err == nil {
					next = first + n - 1
				}
			}
		}

		starred := false

		// The width, the precision and the letter: where each starts, the
		// group of its number and that of its *.
		for _, part := range [][2]int{{2, 3}, {5, 6}} {
			named(part[0])

			if m[2*part[1]] >= 0 {
				out = append(out, verbUse{from: m[2*part[1]], to: m[2*part[1]+1], arg: next})
				next++
				starred = true
			}
		}

		named(7)

		from := m[0]
		if starred {
			from = letter
		}

		out = append(out, verbUse{from: from, to: m[1], arg: next})
		next++
	}

	return out
}

// nodesAt returns the nodes from the file to the innermost one around pos, an
// identifier also when it ends there.
func (s *source) nodesAt(pos token.Pos) []ast.Node {
	var stack, found []ast.Node

	ast.Inspect(s.file, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}

		_, isName := n.(*ast.Ident)
		if pos < n.Pos() || pos > n.End() || pos == n.End() && !isName {
			return false
		}

		stack = append(stack, n)

		if len(stack) > len(found) || isName {
			found = slices.Clone(stack)
		}

		return true
	})

	return found
}

type highlighter struct {
	*source

	tok   *token.File
	found map[[2]int]HighlightKind // by the offsets of its ends
}

// add notes a range. The first kind given to one stays.
func (h *highlighter) add(from, to token.Pos, kind HighlightKind) {
	at := [2]int{h.tok.Offset(from), h.tok.Offset(to)}

	_, known := h.found[at]
	if !known {
		h.found[at] = kind
	}
}

func (h *highlighter) node(n ast.Node, kind HighlightKind) { h.add(n.Pos(), n.End(), kind) }

func (h *highlighter) keyword(at token.Pos, keyword token.Token) {
	h.add(at, at+token.Pos(len(keyword.String())), TextHighlight)
}

// at highlights what goes with the innermost node of stack.
func (h *highlighter) at(stack []ast.Node) {
	switch n := stack[len(stack)-1].(type) {
	case *ast.BasicLit:
		spec, ok := stack[len(stack)-2].(*ast.ImportSpec)
		if ok {
			h.imported(spec)
			return
		}

		h.exits(stack)
	case *ast.ReturnStmt, *ast.FuncDecl, *ast.FuncType:
		h.exits(stack)
	case *ast.Ident:
		h.exits(stack)
		h.names(n)
	case *ast.ForStmt, *ast.RangeStmt:
		h.loop(n, labelOf(stack))
	case *ast.SwitchStmt, *ast.TypeSwitchStmt:
		h.switches(n, labelOf(stack))
	case *ast.BranchStmt:
		h.branch(n, stack[:len(stack)-1])
	}
}

// labelOf returns the label of the innermost node of stack.
func labelOf(stack []ast.Node) *ast.Ident {
	if len(stack) < 2 {
		return nil
	}

	labeled, ok := stack[len(stack)-2].(*ast.LabeledStmt)
	if !ok {
		return nil
	}

	return labeled.Label
}

// branch highlights what a break or continue, inside stack, leaves or goes on with.
func (h *highlighter) branch(b *ast.BranchStmt, stack []ast.Node) {
	if b.Tok != token.BREAK && b.Tok != token.CONTINUE {
		return
	}

	for i, n := range slices.Backward(stack) {
		if b.Label != nil {
			labeled, ok := n.(*ast.LabeledStmt)
			if !ok || h.info.Defs[labeled.Label] != h.info.Uses[b.Label] {
				continue
			}

			switch s := labeled.Stmt.(type) {
			case *ast.ForStmt, *ast.RangeStmt:
				h.loop(s, labeled.Label)
			case *ast.SwitchStmt, *ast.TypeSwitchStmt:
				h.switches(s, labeled.Label)
			}

			return
		}

		switch n.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			h.loop(n, labelOf(stack[:i+1]))
			return
		case *ast.SwitchStmt, *ast.TypeSwitchStmt:
			if b.Tok == token.BREAK {
				h.switches(n, labelOf(stack[:i+1]))
				return
			}
		case *ast.SelectStmt:
			if b.Tok == token.BREAK {
				return
			}
		}
	}
}

// jumpsTo reports whether b names label, the label of the statement looked at.
func (h *highlighter) jumpsTo(b *ast.BranchStmt, label *ast.Ident) bool {
	return label != nil && b.Label != nil && h.info.Uses[b.Label] == h.info.Defs[label]
}

// loop highlights the keyword of loop and what breaks or continues it.
func (h *highlighter) loop(loop ast.Node, label *ast.Ident) {
	h.keyword(loop.Pos(), token.FOR)

	// inSwitch says that a break there does not leave the loop.
	var walk func(n ast.Node, inSwitch bool)

	walk = func(root ast.Node, inSwitch bool) {
		ast.Inspect(root, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ForStmt, *ast.RangeStmt:
				if n != loop {
					h.labeled(n, label)
					return false
				}
			case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
				if n != root {
					walk(n, true)
					return false
				}
			case *ast.BranchStmt:
				if n.Label == nil && (!inSwitch || n.Tok == token.CONTINUE) && (n.Tok == token.BREAK || n.Tok == token.CONTINUE) || h.jumpsTo(n, label) {
					h.node(n, TextHighlight)
				}
			}

			return true
		})
	}

	walk(loop, false)
}

// labeled highlights the branches below root that name label.
func (h *highlighter) labeled(root ast.Node, label *ast.Ident) {
	ast.Inspect(root, func(n ast.Node) bool {
		b, ok := n.(*ast.BranchStmt)
		if ok && h.jumpsTo(b, label) {
			h.node(b, TextHighlight)
		}

		return true
	})
}

// switches highlights the keyword of a switch and what breaks out of it.
func (h *highlighter) switches(stmt ast.Node, label *ast.Ident) {
	h.keyword(stmt.Pos(), token.SWITCH)

	ast.Inspect(stmt, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ForStmt, *ast.RangeStmt, *ast.SelectStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt:
			if n != stmt {
				h.labeled(n, label)
				return false
			}
		case *ast.BranchStmt:
			if n.Tok == token.BREAK && (n.Label == nil || h.jumpsTo(n, label)) {
				h.node(n, TextHighlight)
			}
		}

		return true
	})
}

// function returns the type and body of the function around the innermost node
// of stack, and the return statement on the way. In the arguments of a call and
// the values of a literal there is none: too much would be highlighted.
func function(stack []ast.Node) (typ *ast.FuncType, body *ast.BlockStmt, ret *ast.ReturnStmt) {
	for i, n := range slices.Backward(stack) {
		switch n := n.(type) {
		case *ast.KeyValueExpr:
			return nil, nil, nil
		case *ast.FuncLit:
			return n.Type, n.Body, ret
		case *ast.FuncDecl:
			return n.Type, n.Body, ret
		case *ast.ReturnStmt:
			ret = n
		}

		if i == 0 {
			break
		}

		call, ok := stack[i-1].(*ast.CallExpr)
		if ok && slices.ContainsFunc(call.Args, func(a ast.Expr) bool { return ast.Node(a) == n }) {
			return nil, nil, nil
		}
	}

	return nil, nil, nil
}

// exits highlights, at a func or return keyword, every return of the function,
// and at a result, what each return gives for it.
func (h *highlighter) exits(stack []ast.Node) {
	typ, body, ret := function(stack)
	if typ == nil {
		return
	}

	current := stack[len(stack)-1]
	pos := current.Pos()
	inside := func(n ast.Node) bool { return n.Pos() <= pos && pos < n.End() }
	all := current == ast.Node(ret) || typ.Func <= pos && pos < typ.Func+token.Pos(len("func"))

	var indexes map[int]bool

	switch {
	case all:
		h.keyword(typ.Func, token.FUNC)
	case ret == nil && (typ.Results == nil || !inside(typ.Results)):
		return
	default:
		indexes = h.results(typ, ret, inside)
	}

	if body == nil {
		return
	}

	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if all {
				h.node(n, TextHighlight)
				return false
			}

			for i, result := range n.Results {
				if indexes[i] {
					h.node(result, TextHighlight)
				}
			}

			return false
		}

		return true
	})
}

// results returns which of the results of typ the place asked about is in, and
// highlights its name or field.
func (h *highlighter) results(typ *ast.FuncType, ret *ast.ReturnStmt, inside func(ast.Node) bool) map[int]bool {
	indexes := make(map[int]bool)

	if ret != nil {
		i := slices.IndexFunc(ret.Results, func(r ast.Expr) bool { return inside(r) })
		if i >= 0 {
			indexes[i] = true
		}
	}

	if typ.Results == nil {
		return indexes
	}

	i := 0

	for _, field := range typ.Results.List {
		for j, name := range field.Names {
			if inside(name) || indexes[i+j] {
				h.node(name, TextHighlight)

				indexes[i+j] = true

				return indexes
			}
		}

		if inside(field) || indexes[i] {
			h.node(field, TextHighlight)

			indexes[i] = true

			if inside(field) {
				for j := range field.Names {
					indexes[i+j] = true
				}
			}

			return indexes
		}

		i += max(len(field.Names), 1)
	}

	return indexes
}

// imported highlights an import and what names the package through it.
func (h *highlighter) imported(spec *ast.ImportSpec) {
	h.node(spec, TextHighlight)

	name := h.info.PkgNameOf(spec)
	if name == nil {
		return
	}

	ast.Inspect(h.file, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if ok && h.info.Uses[id] == name {
			h.node(id, TextHighlight)
		}

		return true
	})
}

// denoted is what makes two identifiers name the same: the object, or where a
// variable is declared, which the clauses of a type switch share.
type denoted struct {
	obj gotypes.Object
	pos token.Pos
}

func (h *highlighter) denotes(id *ast.Ident) denoted {
	obj := h.info.ObjectOf(id)

	switch o := obj.(type) {
	case *gotypes.Var:
		if o.Pos().IsValid() {
			return denoted{pos: o.Origin().Pos()}
		}
	case *gotypes.Func:
		return denoted{obj: o.Origin()}
	case nil:
		_, defines := h.info.Defs[id]
		if defines {
			return denoted{pos: id.Pos()}
		}
	}

	return denoted{obj: obj}
}

// names highlights the identifiers of the file that name what id does, those
// that are assigned as writes.
func (h *highlighter) names(id *ast.Ident) {
	want := h.denotes(id)
	same := func(n *ast.Ident) bool { return n.Name == id.Name && h.denotes(n) == want }
	add := func(n *ast.Ident, kind HighlightKind) {
		if n != nil && same(n) {
			h.node(n, kind)
		}
	}

	var written func(e ast.Expr)

	written = func(e ast.Expr) {
		switch e := e.(type) {
		case *ast.Ident:
			add(e, WriteHighlight)
		case *ast.SelectorExpr:
			add(e.Sel, WriteHighlight)
		case *ast.StarExpr:
			written(e.X)
		case *ast.ParenExpr:
			written(e.X)
		}
	}

	ast.Inspect(h.file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for _, e := range n.Lhs {
				written(e)
			}
		case *ast.ValueSpec:
			for _, name := range n.Names {
				written(name)
			}
		case *ast.IncDecStmt:
			written(n.X)
		case *ast.SendStmt:
			written(n.Chan)
		case *ast.RangeStmt:
			written(n.Key)
			written(n.Value)
		case *ast.CompositeLit:
			if structOf(h.info.TypeOf(n)) != nil {
				for _, e := range n.Elts {
					kv, ok := e.(*ast.KeyValueExpr)
					if ok {
						written(kv.Key)
					}
				}
			}
		case *ast.Field:
			for _, name := range n.Names {
				add(name, TextHighlight)
			}
		case *ast.Ident:
			_, isVar := h.info.ObjectOf(n).(*gotypes.Var)
			if isVar {
				add(n, ReadHighlight)
			} else {
				add(n, TextHighlight)
			}
		case *ast.ImportSpec:
			name := h.info.PkgNameOf(n)

			switch {
			case name == nil || want != denoted{obj: name}:
			case n.Name != nil:
				h.node(n.Name, TextHighlight)
			default:
				h.node(n, TextHighlight)
			}
		}

		return true
	})
}

// structOf returns the struct a composite literal of type t fills, or nil.
func structOf(t gotypes.Type) *gotypes.Struct {
	if t == nil {
		return nil
	}

	pointer, ok := t.Underlying().(*gotypes.Pointer)
	if ok {
		t = pointer.Elem()
	}

	s, _ := t.Underlying().(*gotypes.Struct)

	return s
}
