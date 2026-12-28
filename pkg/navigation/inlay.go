package navigation

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/types/typeutil"
)

// The names gopls's hints setting gives the kinds of hints.
const (
	assignVariableTypes    = "assignVariableTypes"
	compositeLiteralFields = "compositeLiteralFields"
	compositeLiteralTypes  = "compositeLiteralTypes"
	constantValues         = "constantValues"
	functionTypeParameters = "functionTypeParameters"
	ignoredError           = "ignoredError"
	parameterNames         = "parameterNames"
	rangeVariableTypes     = "rangeVariableTypes"
)

// HintKind is the protocol's number for what a hint shows.
type HintKind int

const (
	OtherHint HintKind = iota
	TypeHint
	ParameterHint
)

// Hint is text an editor shows in the code without its being there.
type Hint struct {
	Offset            int
	Label             string
	Kind              HintKind
	PadLeft, PadRight bool
	Edits             []Insertion // what writes it into the code, if anything can
}

// longestLabel is where a label is cut.
const longestLabel = 28

// InlayHints returns the hints of the kinds enabled between the offsets from
// and to of the file at path, by their place.
func (s *Snapshot) InlayHints(ctx context.Context, path string, from, to int, enabled map[string]bool) ([]Hint, error) {
	if !slices.ContainsFunc([]string{
		assignVariableTypes, compositeLiteralFields, compositeLiteralTypes, constantValues,
		functionTypeParameters, ignoredError, parameterNames, rangeVariableTypes,
	}, func(kind string) bool { return enabled[kind] }) {
		return nil, nil
	}

	src, done, err := s.n.source(ctx, path)
	if errors.Is(err, ErrNotIncluded) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("snapshot inlay hints: %w", err)
	}

	defer done()

	h := hinter{source: src, tok: src.fset.File(src.file.FileStart), q: src.qualifier(), enabled: enabled}

	for _, decl := range src.file.Decls {
		if h.tok.Offset(decl.Pos()) > to || h.tok.Offset(min(decl.End(), token.Pos(h.tok.Base()+h.tok.Size()))) < from {
			continue
		}

		err := ctx.Err()
		if err != nil {
			return nil, fmt.Errorf("snapshot inlay hints: %w", err)
		}

		ast.Inspect(decl, func(n ast.Node) bool {
			h.node(n)
			return true
		})
	}

	h.hints = slices.DeleteFunc(h.hints, func(hint Hint) bool { return hint.Offset < from || hint.Offset > to })
	slices.SortStableFunc(h.hints, func(a, b Hint) int { return cmp.Compare(a.Offset, b.Offset) })

	return h.hints, nil
}

type hinter struct {
	*source

	tok     *token.File
	q       gotypes.Qualifier
	enabled map[string]bool
	hints   []Hint
}

func (h *hinter) add(at token.Pos, label string, hint Hint) {
	// A tree of broken code may reach past the text.
	if int(at) > h.tok.Base()+h.tok.Size() {
		return
	}

	if len(label) > longestLabel+len("...") {
		label = strings.ToValidUTF8(label[:longestLabel], "") + "..."
	}

	hint.Offset, hint.Label = h.tok.Offset(at), label
	h.hints = append(h.hints, hint)
}

func (h *hinter) node(node ast.Node) {
	switch n := node.(type) {
	case *ast.CallExpr:
		if h.enabled[parameterNames] {
			h.parameters(n)
		}

		if h.enabled[functionTypeParameters] {
			h.typeArguments(n)
		}
	case *ast.ExprStmt:
		if h.enabled[ignoredError] {
			h.ignored(n)
		}
	case *ast.AssignStmt:
		if h.enabled[assignVariableTypes] && n.Tok == token.DEFINE {
			for _, e := range n.Lhs {
				h.typeOf(e)
			}
		}
	case *ast.GenDecl:
		h.declaration(n)
	case *ast.RangeStmt:
		if h.enabled[rangeVariableTypes] {
			h.typeOf(n.Key)
			h.typeOf(n.Value)
		}
	case *ast.CompositeLit:
		if h.enabled[compositeLiteralTypes] {
			h.literalType(n)
		}

		if h.enabled[compositeLiteralFields] {
			h.fields(n)
		}
	}
}

func (h *hinter) typeOf(e ast.Expr) {
	if e == nil {
		return
	}

	t := h.info.TypeOf(e)
	if t == nil || t == gotypes.Typ[gotypes.Invalid] {
		return
	}

	h.add(e.End(), gotypes.TypeString(t, h.q), Hint{Kind: TypeHint, PadLeft: true})
}

func (h *hinter) declaration(decl *ast.GenDecl) {
	for _, spec := range decl.Specs {
		spec, ok := spec.(*ast.ValueSpec)

		switch {
		case !ok:
		case decl.Tok == token.VAR && spec.Type == nil && h.enabled[assignVariableTypes]:
			for _, name := range spec.Names {
				h.typeOf(name)
			}
		case decl.Tok == token.CONST && h.enabled[constantValues]:
			h.constants(spec)
		}
	}
}

// constants shows the values of spec unless each is written as one.
func (h *hinter) constants(spec *ast.ValueSpec) {
	show := len(spec.Values) == 0

	var values []string

	for i, name := range spec.Names {
		c, ok := h.info.ObjectOf(name).(*gotypes.Const)
		if !ok || c.Val().Kind() == constant.Unknown {
			continue
		}

		if len(spec.Names) == len(spec.Values) {
			switch spec.Values[i].(type) {
			case *ast.BadExpr:
				continue
			case *ast.BasicLit:
			default:
				show = show || c.Val().Kind() != constant.Bool
			}
		}

		values = append(values, c.Val().String())
	}

	if show && len(values) > 0 {
		h.add(spec.End(), "= "+strings.Join(values, ", "), Hint{PadLeft: true})
	}
}

func (h *hinter) parameters(call *ast.CallExpr) {
	t := h.info.TypeOf(call.Fun)
	if t == nil {
		return
	}

	sig, ok := t.Underlying().(*gotypes.Signature)
	if !ok {
		return
	}

	params := sig.Params()

	for i, arg := range call.Args[:min(len(call.Args), params.Len())] {
		name := params.At(i).Name()

		id, isName := arg.(*ast.Ident)
		if name == "" || isName && id.Name == name {
			continue
		}

		if sig.Variadic() && i == params.Len()-1 {
			name += "..."
		}

		h.add(arg.Pos(), name+":", Hint{Kind: ParameterHint, PadRight: true})
	}
}

// typeArguments shows the type arguments of a call that are inferred.
func (h *hinter) typeArguments(call *ast.CallExpr) {
	var (
		name    *ast.Ident
		at      token.Pos
		written int
	)

	switch f := call.Fun.(type) {
	case *ast.IndexExpr:
		name, at, written = lastName(f.X), f.Index.End(), 1
	case *ast.IndexListExpr:
		name, written = lastName(f.X), len(f.Indices)
		if written > 0 {
			at = f.Indices[written-1].End()
		}
	default:
		name = lastName(f)
		if name != nil {
			at = name.End()
		}
	}

	if name == nil {
		return
	}

	args := h.info.Instances[name].TypeArgs
	if args == nil || args.Len() <= written {
		return
	}

	var inferred []string
	for i := written; i < args.Len(); i++ {
		inferred = append(inferred, gotypes.TypeString(args.At(i), h.q))
	}

	label := "[" + strings.Join(inferred, ", ") + "]"
	if written > 0 {
		label = ", " + strings.Join(inferred, ", ")
	}

	h.add(at, label, Hint{Kind: TypeHint})
}

// intended are what a comment says on the line of a call whose error is
// ignored on purpose.
var intended = []string{"ignore error", "discard error", "can't fail", "cannot fail"}

// neverFail are functions and methods whose error nobody checks.
var neverFail = map[string]bool{
	"fmt.Print": true, "fmt.Printf": true, "fmt.Println": true,
	"fmt.Fprint": true, "fmt.Fprintf": true, "fmt.Fprintln": true,
	"(*bytes.Buffer).Write": true, "(*bytes.Buffer).WriteByte": true, "(*bytes.Buffer).WriteRune": true, "(*bytes.Buffer).WriteString": true,
	"(*strings.Builder).Write": true, "(*strings.Builder).WriteByte": true, "(*strings.Builder).WriteRune": true, "(*strings.Builder).WriteString": true,
	"io.WriteString":             true,
	"(*hash/maphash.Hash).Write": true, "(*hash/maphash.Hash).WriteByte": true, "(*hash/maphash.Hash).WriteString": true,
}

func (h *hinter) ignored(stmt *ast.ExprStmt) {
	call, ok := stmt.X.(*ast.CallExpr)
	if !ok {
		return
	}

	t := h.info.TypeOf(call)

	results, ok := t.(*gotypes.Tuple)
	if ok && results.Len() > 0 {
		t = results.At(results.Len() - 1).Type()
	}

	if t == nil || !gotypes.Identical(t, gotypes.Universe.Lookup("error").Type()) {
		return
	}

	fn, ok := typeutil.Callee(h.info, call).(*gotypes.Func)
	if ok && neverFail[fn.Origin().FullName()] {
		return
	}

	line := h.tok.Line(stmt.End())

	for _, group := range h.file.Comments {
		if group.Pos() >= stmt.End() && h.tok.Line(group.Pos()) == line &&
			slices.ContainsFunc(intended, func(s string) bool { return strings.Contains(group.Text(), s) }) {
			return
		}
	}

	h.add(stmt.End(), " // ignore error", Hint{})
}

// literalType shows the type of a composite literal that leaves it out.
func (h *hinter) literalType(lit *ast.CompositeLit) {
	t := h.info.TypeOf(lit)
	if t == nil || lit.Type != nil {
		return
	}

	prefix := ""

	pointer, ok := t.Underlying().(*gotypes.Pointer)
	if ok {
		prefix, t = "&", pointer.Elem()
	}

	h.add(lit.Lbrace, prefix+gotypes.TypeString(t, h.q), Hint{Kind: TypeHint})
}

// fields shows the fields that the values of a struct literal go to, and the
// embedded ones that a key goes through.
func (h *hinter) fields(lit *ast.CompositeLit) {
	s := structOf(h.info.TypeOf(lit))
	if s == nil {
		return
	}

	first := len(h.hints)

	var edits []Insertion

	for i, e := range lit.Elts {
		var label strings.Builder

		pad := false
		kv, keyed := e.(*ast.KeyValueExpr)

		switch {
		case keyed:
			label.WriteString(h.through(s, kv.Key))
		case i < s.NumFields():
			label.WriteString(s.Field(i).Name() + ":")

			pad = true
		}

		if label.Len() == 0 {
			continue
		}

		h.add(e.Pos(), label.String(), Hint{Kind: ParameterHint, PadRight: pad})
		edits = append(edits, Insertion{Offset: h.tok.Offset(e.Pos()), Text: label.String()})
	}

	// Keys and values alone cannot be mixed, so any of them writes all.
	for i := first; i < len(h.hints); i++ {
		h.hints[i].Edits = edits
	}
}

// through returns the embedded fields that key, a field of s, is promoted through.
func (h *hinter) through(s *gotypes.Struct, key ast.Expr) string {
	id, ok := key.(*ast.Ident)
	if !ok {
		return ""
	}

	var pkg *gotypes.Package

	obj := h.info.Uses[id]
	if obj != nil {
		pkg = obj.Pkg()
	}

	_, index, _ := gotypes.LookupFieldOrMethod(s, true, pkg, id.Name)

	var out strings.Builder

	for _, i := range index[:max(len(index)-1, 0)] {
		field := s.Field(i)
		out.WriteString(field.Name() + ".")

		t := field.Type()

		pointer, ok := t.Underlying().(*gotypes.Pointer)
		if ok {
			t = pointer.Elem()
		}

		s, ok = t.Underlying().(*gotypes.Struct)
		if !ok {
			break
		}
	}

	return out.String()
}
