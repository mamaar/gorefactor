package refactor

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/types"
)

// Signature is the signature of a function declaration, to edit as text.
type Signature struct {
	// From and To are the offsets of the text, from the func keyword.
	From, To int
	// Text is the signature on one line.
	Text string
	// Name is the function's, and Receiver that of its receiver's type, or "".
	Name, Receiver string
}

func refuseSignature(format string, args ...any) error {
	return &types.RefactorError{Type: types.InvalidOperation, Message: "cannot change the signature: " + fmt.Sprintf(format, args...)}
}

// SignatureAt returns the signature whose func keyword has offset in content;
// found is false when none has. The error says why it cannot be edited.
func SignatureAt(content []byte, offset int) (sig Signature, found bool, err error) {
	fset := token.NewFileSet()
	file, parseErr := parser.ParseFile(fset, "", content, parser.ParseComments)

	if file == nil {
		return sig, false, nil
	}

	at := func(p token.Pos) int { return fset.Position(p).Offset }

	for _, d := range file.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || offset < at(fn.Type.Func) || offset > at(fn.Type.Func)+len("func") {
			continue
		}

		sig = Signature{From: at(fn.Type.Func), To: at(fn.Type.End()), Name: fn.Name.Name}

		if fn.Recv != nil && len(fn.Recv.List) == 1 {
			sig.Receiver = receiverTypeName(fn)
		}

		commented := slices.ContainsFunc(file.Comments, func(g *ast.CommentGroup) bool {
			return g.End() > fn.Type.Func && g.Pos() < fn.Type.End()
		})

		switch {
		case parseErr != nil:
			return sig, true, refuseSignature("the file does not parse")
		case hasTypeParams(fn):
			return sig, true, refuseSignature("%s %s", sig.Name, genericUnsupported)
		case fn.Recv == nil && (sig.Name == "init" || sig.Name == "main" && file.Name.Name == "main"):
			return sig, true, refuseSignature("%s must have no parameters", sig.Name)
		case fn.Body == nil:
			return sig, true, refuseSignature("%s has no body", sig.Name)
		case commented:
			return sig, true, refuseSignature("it has comments, which would be lost")
		}

		sig.Text = oneLine(content[sig.From:sig.To])

		return sig, true, nil
	}

	return sig, false, nil
}

type lexeme struct {
	tok      token.Token
	from, to int
	text     string
}

// lexemes are the tokens of src, without the commas and semicolons that the
// end of a list makes optional.
func lexemes(src []byte) []lexeme {
	var s scanner.Scanner

	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	s.Init(file, src, nil, 0)

	var out []lexeme

	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}

		from := file.Offset(pos)

		if lit == "" || tok == token.SEMICOLON {
			lit = tok.String()
		}

		to := from + len(lit)
		if tok == token.SEMICOLON {
			to, lit = from, ";"
		}

		closing := tok == token.RPAREN || tok == token.RBRACK || tok == token.RBRACE

		if n := len(out); closing && n > 0 && (out[n-1].tok == token.COMMA || out[n-1].tok == token.SEMICOLON) {
			out = out[:n-1]
		}

		out = append(out, lexeme{tok: tok, from: from, to: to, text: lit})
	}

	// The scanner ends the last line with a semicolon.
	if n := len(out); n > 0 && out[n-1].tok == token.SEMICOLON {
		out = out[:n-1]
	}

	return out
}

// sameTokens reports whether a and b are the same code.
func sameTokens(a, b []byte) bool {
	return slices.EqualFunc(lexemes(a), lexemes(b), func(x, y lexeme) bool { return x.text == y.text })
}

// oneLine writes src, a signature without comments, on one line.
func oneLine(src []byte) string {
	if !bytes.ContainsRune(src, '\n') {
		return string(src)
	}

	var out strings.Builder

	var last lexeme

	for i, l := range lexemes(src) {
		gap := ""
		if i > 0 && l.from >= last.to {
			gap = string(src[last.to:l.from])
		}

		opening := last.tok == token.LPAREN || last.tok == token.LBRACK || last.tok == token.LBRACE
		closing := l.tok == token.RPAREN || l.tok == token.RBRACK || l.tok == token.RBRACE

		switch {
		case l.tok == token.SEMICOLON:
		case strings.Contains(gap, "\n") && (opening || closing):
		case strings.ContainsAny(gap, "\n,;"):
			// A comma or semicolon that was dropped before a closing one is not missed.
			if !closing {
				out.WriteString(" ")
			}
		default:
			out.WriteString(gap)
		}

		out.WriteString(l.text)

		last = l
	}

	return out.String()
}

// declared is a parsed function declaration and its text.
type declared struct {
	fn   *ast.FuncDecl
	fset *token.FileSet
	src  []byte
}

func (d declared) text(from, to token.Pos) []byte {
	return d.src[d.fset.Position(from).Offset:d.fset.Position(to).Offset]
}

func (d declared) list(f *ast.FieldList) []byte {
	if f == nil {
		return nil
	}

	return d.text(f.Pos(), f.End())
}

func (d declared) params() []Parameter {
	var params []Parameter

	for _, field := range d.fn.Type.Params.List {
		typ := string(d.text(field.Type.Pos(), field.Type.End()))

		if len(field.Names) == 0 {
			params = append(params, Parameter{Type: typ})
		}

		for _, name := range field.Names {
			params = append(params, Parameter{Name: name.Name, Type: typ})
		}
	}

	return params
}

// parseSignature parses text as a signature and nothing else.
func parseSignature(text string) (declared, error) {
	d := declared{fset: token.NewFileSet(), src: []byte("package p\n" + strings.TrimSpace(text))}
	not := refuseSignature("%q is not a signature", text)

	file, err := parser.ParseFile(d.fset, "", d.src, parser.ParseComments)
	if err != nil || len(file.Decls) != 1 || len(file.Comments) > 0 {
		return d, not
	}

	fn, ok := file.Decls[0].(*ast.FuncDecl)
	if !ok || fn.Body != nil || d.fset.Position(fn.End()).Offset != len(d.src) {
		return d, not
	}

	d.fn = fn

	return d, nil
}

// signatureEdit is what turns one parameter list into another.
type signatureEdit struct {
	subcommand string
	params     []Parameter
	// added is the index of the added parameter, or -1.
	added int
}

// diffParams matches the parameters by name. The planners make one kind of
// change at a time: one parameter added or removed, or all put in another order.
func diffParams(old, updated []Parameter) (signatureEdit, error) {
	edit := signatureEdit{added: -1}
	byName := make(map[string]Parameter, len(old))

	for _, p := range old {
		byName[p.Name] = p
	}

	var added, kept []Parameter

	seen := make(map[string]bool, len(updated))

	for i, p := range updated {
		switch {
		case p.Name == "" || p.Name == "_":
			return edit, refuseSignature("a new parameter needs a name")
		case seen[p.Name]:
			return edit, refuseSignature("%s is there twice", p.Name)
		case i < len(updated)-1 && strings.HasPrefix(p.Type, "..."):
			return edit, refuseSignature("only the last parameter can be variadic")
		}

		seen[p.Name] = true

		was, ok := byName[p.Name]
		if !ok {
			edit.added = i
			added = append(added, p)

			continue
		}

		if !sameTokens([]byte(was.Type), []byte(p.Type)) {
			return edit, refuseSignature("the type of %s changes", p.Name)
		}

		kept = append(kept, was)
	}

	var removed, left []Parameter

	for _, p := range old {
		if seen[p.Name] {
			left = append(left, p)
		} else {
			removed = append(removed, p)
		}
	}

	for _, gone := range removed {
		for _, p := range added {
			if sameTokens([]byte(gone.Type), []byte(p.Type)) {
				return edit, refuseSignature("%s cannot be told from %s renamed: rename parameters by themselves", p.Name, gone.Name)
			}
		}
	}

	moved := !slices.Equal(kept, left)

	switch {
	case len(added)+len(removed) > 1 || moved && len(added)+len(removed) > 0:
		return edit, refuseSignature("add, remove or reorder parameters one at a time")
	case len(added) == 1:
		edit.subcommand = "add_param"
		edit.params = slices.Insert(kept, edit.added, added[0])
	case len(removed) == 1:
		edit.subcommand, edit.params = "remove_param", kept
	case moved:
		edit.subcommand, edit.params = "move_param", kept
	default:
		return edit, refuseSignature("that is already the signature")
	}

	return edit, nil
}

// EditSignature makes text the signature of the declaration of ws whose func
// keyword is at offset in the file at path.
func (e *DefaultEngine) EditSignature(ws *types.Workspace, path string, offset int, text string) (*types.RefactoringPlan, error) {
	file, pkg, err := ws.FindFile(path)
	if err != nil {
		return nil, fmt.Errorf("edit signature: %w", err)
	}

	sig, found, err := SignatureAt(file.OriginalContent, offset)
	if err != nil {
		return nil, err
	}

	if !found {
		return nil, refuseSignature("there is no declaration here")
	}

	old, err := parseSignature(string(file.OriginalContent[sig.From:sig.To]))
	if err != nil {
		return nil, err
	}

	before := old.params()
	unnamed := slices.ContainsFunc(before, func(p Parameter) bool { return p.Name == "" || p.Name == "_" })

	if unnamed && !sameTokens(old.src, []byte("package p\n"+text)) {
		return nil, refuseSignature("%s has a parameter without a name, which cannot be matched", sig.Name)
	}

	updated, err := parseSignature(text)
	if err != nil {
		return nil, err
	}

	switch {
	case updated.fn.Name.Name != sig.Name:
		return nil, refuseSignature("the name stays: rename %s by itself", sig.Name)
	case !sameTokens(old.list(old.fn.Recv), updated.list(updated.fn.Recv)):
		return nil, refuseSignature("the receiver stays")
	case updated.fn.Type.TypeParams != nil:
		return nil, refuseSignature("type parameters cannot be changed")
	case !sameTokens(old.list(old.fn.Type.Results), updated.list(updated.fn.Type.Results)):
		return nil, refuseSignature("the results cannot be changed here")
	}

	edit, err := diffParams(before, updated.params())
	if err != nil {
		return nil, err
	}

	name := sig.Name
	if sig.Receiver != "" {
		name = sig.Receiver + "." + name
	}

	req := ChangeSignatureRequest{
		FunctionName: name, SourceFile: path, NewParams: edit.params,
		Scope: types.WorkspaceScope, Subcommand: edit.subcommand, NewParamPosition: -1,
	}

	// A variadic parameter is added without an argument.
	if edit.added >= 0 && !strings.HasPrefix(edit.params[edit.added].Type, "...") {
		e.EnsureTypeCheckedPackage(ws, pkg.Path)

		req.DefaultValue, err = zeroValueAt(ws, typesPkgOf(pkg, file), file, edit.params[edit.added].Type)
		if err != nil {
			return nil, err
		}

		req.NewParamPosition = edit.added

		if typ := edit.params[edit.added].Type; req.DefaultValue == typ+"{}" {
			req.DefaultType = typ
		}
	}

	plan, err := e.ChangeSignatureAcrossConfigs(req)
	if err != nil {
		return nil, err
	}

	if edit.added >= 0 {
		err = e.checkNameFree(ws, plan, edit.params[edit.added].Name)
		if err != nil {
			return nil, err
		}
	}

	return plan, nil
}

// zeroValueAt writes the zero value of the type typ means in file.
func zeroValueAt(ws *types.Workspace, pkg *gotypes.Package, file *types.File, typ string) (string, error) {
	if pkg == nil {
		return "", refuseSignature("the package has no type information")
	}

	value, err := gotypes.Eval(ws.FileSet, pkg, file.AST.Name.End(), typ)
	if err != nil || !value.IsType() {
		return "", refuseSignature("cannot tell what %s is here", typ)
	}

	switch u := value.Type.Underlying().(type) {
	case *gotypes.Basic:
		switch info := u.Info(); {
		case info&gotypes.IsString != 0:
			return `""`, nil
		case info&gotypes.IsBoolean != 0:
			return "false", nil
		case info&gotypes.IsNumeric != 0:
			return "0", nil
		case u.Kind() == gotypes.UnsafePointer:
			return "nil", nil
		}

		return "", refuseSignature("cannot tell what %s is here", typ)
	case *gotypes.Struct, *gotypes.Array:
		return typ + "{}", nil
	}

	return "nil", nil
}

// checkNameFree refuses a parameter name that a body it is added to already
// writes, which would come to mean the parameter.
func (e *DefaultEngine) checkNameFree(ws *types.Workspace, plan *types.RefactoringPlan, name string) error {
	for _, c := range plan.Changes {
		file := e.set.Sources().File(c.File)
		if file == nil || file.AST == nil {
			continue
		}

		at := ws.FileSet.Position

		for _, d := range file.AST.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil || c.Start < at(fn.Pos()).Offset || c.Start >= at(fn.Body.Pos()).Offset {
				continue
			}

			if writesName(fn.Body, name) {
				return refuseSignature("the body of %s already uses %s", fn.Name.Name, name)
			}
		}
	}

	return nil
}

func writesName(body ast.Node, name string) bool {
	found := false

	var visit func(ast.Node) bool

	visit = func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			ast.Inspect(n.X, visit)
			return false
		case *ast.Ident:
			found = found || n.Name == name
		}

		return true
	}
	ast.Inspect(body, visit)

	return found
}
