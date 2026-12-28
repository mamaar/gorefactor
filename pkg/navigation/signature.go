package navigation

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"
)

// Signature is what a call takes and which argument is being written.
type Signature struct {
	Label  string
	Params []string // as they are written in Label
	Doc    string
	Active int // the parameter at the place asked about, -1 for none
}

// SignatureHelp describes the function of the innermost call around offset of
// the file at path, or of the function named there, or returns nil. The call
// need not be finished. In a string it answers only when explicit, asked for by
// the user rather than by typing.
func (s *Snapshot) SignatureHelp(ctx context.Context, path string, offset int, explicit bool) (*Signature, error) {
	content, err := s.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("snapshot signature help: %w", err)
	}

	call := callAround(content, offset)
	if call.inString && !explicit {
		return nil, nil //nolint:nilnil // nothing to show
	}

	src, done, err := s.n.source(ctx, path)
	if errors.Is(err, ErrNotIncluded) {
		return nil, nil //nolint:nilnil // nothing to show
	}

	if err != nil {
		return nil, fmt.Errorf("snapshot signature help: %w", err)
	}

	defer done()

	id, err := src.identAt(offset)
	if err == nil {
		named, ok := s.namedFunction(src, id)
		if ok {
			return named, nil
		}
	}

	if call.paren < 0 {
		return nil, nil //nolint:nilnil // not in a call
	}

	help, found := s.signatureAt(src, call)
	if found {
		return help, nil
	}

	// The text as it stands shows no call, so its arguments give way to the
	// name completion looks for.
	q := &completion{s: s, ctx: ctx, path: path, content: content, offset: offset, start: call.paren + 1, end: call.end}

	checked, err := q.check()
	if err != nil || checked == nil {
		return nil, err
	}

	defer checked.release()

	scratch := &source{view: checked.view, fset: checked.fset, file: checked.file, info: checked.info, pkg: checked.pkg.Path()}
	help, _ = s.signatureAt(scratch, call)

	return help, nil
}

// openCall is the call the text before a place leaves open.
type openCall struct {
	paren    int // offset of its parenthesis, -1 without one
	end      int // of its arguments: its closing parenthesis, or the place
	argument int // the commas between the parenthesis and the place
	inString bool
}

// callAround goes by the brackets alone, so that the call need not parse.
func callAround(content []byte, offset int) openCall {
	var (
		s     scanner.Scanner
		stack []opened
		ats   []int
		last  token.Token
	)

	out := openCall{paren: -1, end: offset}
	file := token.NewFileSet().AddFile("", -1, len(content))
	s.Init(file, content, nil, 0)

	open := -1 // the depth of the call, once the place is passed

	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}

		at := file.Offset(pos)

		if at >= offset && open < 0 {
			open = out.find(stack, ats)
			if open < 0 {
				return out
			}
		}

		if tok == token.STRING && at < offset && offset < at+len(lit) {
			out.inString = true
		}

		switch tok {
		case token.FUNC:
			// A declaration closes all before it.
			if at == 0 || content[at-1] == '\n' {
				stack, ats = stack[:0], ats[:0]
			}
		case token.LPAREN, token.LBRACK, token.LBRACE:
			stack, ats = append(stack, opened{kind: tok, after: last}), append(ats, at)
		case token.COMMA:
			if len(stack) > 0 && at < offset {
				stack[len(stack)-1].commas++
			}
		case token.RPAREN, token.RBRACK, token.RBRACE:
			if open >= 0 && len(stack) == open+1 {
				if tok == token.RPAREN {
					out.end = at
				}

				return out
			}

			if len(stack) > 0 {
				stack, ats = stack[:len(stack)-1], ats[:len(ats)-1]
			}
		}

		last = tok
	}

	if open < 0 {
		out.find(stack, ats)
	}

	return out
}

// find takes the innermost bracket of stack that opens the arguments of a call,
// and returns its depth, or -1. A block or a literal in between hides it.
func (c *openCall) find(stack []opened, ats []int) int {
	for i, open := range slices.Backward(stack) {
		switch {
		case open.kind == token.LBRACE:
			return -1
		case open.kind != token.LPAREN:
		case open.after == token.FUNC:
			return -1
		case open.after == token.IDENT || open.after == token.RPAREN || open.after == token.RBRACK || open.after == token.RBRACE:
			c.paren, c.argument = ats[i], open.commas
			return i
		}
	}

	return -1
}

// namedFunction describes the function id names, called or not.
func (s *Snapshot) namedFunction(src *source, id *ast.Ident) (*Signature, bool) {
	obj := src.info.Uses[id]
	if obj == nil {
		return nil, false
	}

	// A builtin has a signature only where the check gives its call one.
	t := src.info.TypeOf(id)
	if t == nil {
		return nil, false
	}

	_, isFunc := t.Underlying().(*gotypes.Signature)
	_, isType := obj.(*gotypes.TypeName)

	if !isFunc || isType {
		return nil, false
	}

	var fun ast.Expr = id

	ast.Inspect(src.file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if ok && sel.Sel == id {
			fun = sel
		}

		return true
	})

	help, ok := s.describeCall(src, fun)
	if !ok {
		return nil, false
	}

	help.Active = -1

	return help, true
}

// signatureAt describes the call of src whose parenthesis is at call's, if it
// has one and what it calls has a type.
func (s *Snapshot) signatureAt(src *source, call openCall) (*Signature, bool) {
	tok := src.fset.File(src.file.FileStart)
	paren := tok.Pos(call.paren)

	var found *ast.CallExpr

	ast.Inspect(src.file, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if ok && c.Lparen == paren {
			found = c
		}

		return found == nil
	})

	if found == nil {
		return nil, false
	}

	help, ok := s.describeCall(src, found.Fun)
	if !ok {
		// A conversion is a call that has nothing to say.
		return nil, src.info.Types[found.Fun].IsType()
	}

	switch n := len(help.Params); {
	case n == 0:
		help.Active = -1
	case call.argument >= n && strings.Contains(help.Params[n-1], "..."):
		help.Active = n - 1
	default:
		help.Active = call.argument
	}

	return help, true
}

// describeCall describes what calling fun takes.
func (s *Snapshot) describeCall(src *source, fun ast.Expr) (*Signature, bool) {
	var obj gotypes.Object

	switch f := ast.Unparen(fun).(type) {
	case *ast.Ident:
		obj = src.info.ObjectOf(f)
	case *ast.SelectorExpr:
		obj = src.info.ObjectOf(f.Sel)
	case *ast.IndexExpr:
		obj = src.info.ObjectOf(lastName(f.X))
	case *ast.IndexListExpr:
		obj = src.info.ObjectOf(lastName(f.X))
	}

	builtin, ok := obj.(*gotypes.Builtin)
	if ok {
		return s.builtinSignature(builtin)
	}

	tv := src.info.Types[fun]
	if tv.IsType() || tv.Type == nil {
		return nil, false
	}

	sig, ok := tv.Type.Underlying().(*gotypes.Signature)
	if !ok {
		return nil, false
	}

	name, q := "func", src.qualifier()

	out := &Signature{}

	if obj != nil {
		name = obj.Name()

		if obj.Pkg() != nil {
			out.Doc = Describe(src.view, obj, q).Doc
		}
	}

	params := make([]string, sig.Params().Len())

	for i := range params {
		p := sig.Params().At(i)
		typ := gotypes.TypeString(p.Type(), q)

		slice, ok := p.Type().(*gotypes.Slice)
		if ok && sig.Variadic() && i == len(params)-1 {
			typ = "..." + gotypes.TypeString(slice.Elem(), q)
		}

		params[i] = strings.TrimSpace(p.Name() + " " + typ)
	}

	out.Params = params
	out.Label = name + "(" + strings.Join(params, ", ") + ")" + resultsOf(sig, q)

	return out, true
}

// lastName returns the identifier an expression ends with, or nil.
func lastName(e ast.Expr) *ast.Ident {
	switch e := e.(type) {
	case *ast.Ident:
		return e
	case *ast.SelectorExpr:
		return e.Sel
	}

	return nil
}

func resultsOf(sig *gotypes.Signature, q gotypes.Qualifier) string {
	results := sig.Results()
	if results.Len() == 0 {
		return ""
	}

	written := make([]string, results.Len())

	for i := range written {
		r := results.At(i)
		written[i] = strings.TrimSpace(r.Name() + " " + gotypes.TypeString(r.Type(), q))
	}

	if len(written) == 1 && results.At(0).Name() == "" {
		return " " + written[0]
	}

	return " (" + strings.Join(written, ", ") + ")"
}

// builtinSignature reads what a builtin takes from the file that documents it:
// its type says nothing.
func (s *Snapshot) builtinSignature(obj *gotypes.Builtin) (*Signature, bool) {
	declared, err := s.n.builtin(obj)
	if err != nil {
		return nil, false
	}

	fset := token.NewFileSet()

	file, err := parser.ParseFile(fset, declared.Path, nil, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, false
	}

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != obj.Name() {
			continue
		}

		fields := func(list *ast.FieldList) (out []string) {
			if list == nil {
				return nil
			}

			for _, field := range list.List {
				typ := gotypes.ExprString(field.Type)
				if len(field.Names) == 0 {
					out = append(out, typ)
				}

				for _, name := range field.Names {
					out = append(out, name.Name+" "+typ)
				}
			}

			return out
		}

		help := &Signature{Params: fields(fn.Type.Params), Doc: fn.Doc.Text(), Active: -1}
		help.Label = obj.Name() + "(" + strings.Join(help.Params, ", ") + ")"

		results := fields(fn.Type.Results)

		switch {
		case len(results) == 0:
		case len(results) == 1 && len(fn.Type.Results.List[0].Names) == 0:
			help.Label += " " + results[0]
		default:
			help.Label += " (" + strings.Join(results, ", ") + ")"
		}

		return help, true
	}

	return nil, false
}
