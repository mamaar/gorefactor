package navigation

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// TokenKind is an index into TokenKinds.
type TokenKind int

const (
	namespaceToken TokenKind = iota
	typeToken
	typeParameterToken
	parameterToken
	propertyToken
	variableToken
	functionToken
	methodToken
	macroToken
	keywordToken
	commentToken
	stringToken
	numberToken
	operatorToken
	labelToken
)

// TokenKinds are the protocol's names of the kinds of tokens, gopls's in its order.
var TokenKinds = []string{
	"namespace", "type", "typeParameter", "parameter", "property", "variable", "function", "method",
	"macro", "keyword", "comment", "string", "number", "operator", "label",
}

// The bits of a token's modifiers, in the order of TokenModifiers.
const (
	definitionModifier = 1 << iota
	readonlyModifier
	defaultLibraryModifier
	staticModifier
	arrayModifier
	boolModifier
	chanModifier
	formatModifier
	interfaceModifier
	mapModifier
	numberModifier
	pointerModifier
	signatureModifier
	sliceModifier
	stringModifier
	structModifier
	shadowingModifier
)

// TokenModifiers are the protocol's names of the modifiers, gopls's in its order.
var TokenModifiers = []string{
	"definition", "readonly", "defaultLibrary", "static", "array", "bool", "chan", "format", "interface",
	"map", "number", "pointer", "signature", "slice", "string", "struct", "shadowing",
}

// Token is a range of one line and what it is.
type Token struct {
	Offset, End int
	Kind        TokenKind
	Modifiers   uint32
}

// SemanticTokens returns what is written between the offsets from and to of the
// file at path, in order.
func (s *Snapshot) SemanticTokens(ctx context.Context, path string, from, to int) ([]Token, error) {
	src, done, err := s.n.source(ctx, path)
	if errors.Is(err, ErrNotIncluded) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("snapshot semantic tokens: %w", err)
	}

	defer done()

	content, err := s.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("snapshot semantic tokens: %w", err)
	}

	t := tokenizer{source: src, tok: src.fset.File(src.file.FileStart), content: content, from: from, to: to}

	err = t.walk(ctx)
	if err != nil {
		return nil, fmt.Errorf("snapshot semantic tokens: %w", err)
	}

	t.comments(t.packageImports(filepath.Dir(path)))
	// Operators come after what is around them.
	slices.SortFunc(t.tokens, func(a, b Token) int { return cmp.Compare(a.Offset, b.Offset) })

	// The names the parser makes up in broken code can lie over others, which
	// the protocol forbids.
	end := 0

	return slices.DeleteFunc(t.tokens, func(token Token) bool {
		if token.Offset < end {
			return true
		}

		end = token.End

		return false
	}), nil
}

type tokenizer struct {
	*source

	tok      *token.File
	content  []byte
	from, to int
	stack    []ast.Node
	tokens   []Token
}

// add notes the token of length bytes at pos, if it is on one line and in range.
func (t *tokenizer) add(pos token.Pos, length int, kind TokenKind, modifiers uint32) {
	if !pos.IsValid() || length <= 0 {
		return
	}

	from := int(pos) - t.tok.Base()
	to := from + length
	// A tree of broken code may reach past the text.
	if from >= t.to || to <= t.from || to > len(t.content) || slices.Contains(t.content[from:to], '\n') {
		return
	}

	t.tokens = append(t.tokens, Token{Offset: from, End: to, Kind: kind, Modifiers: modifiers})
}

// lines adds one token for each line of what is from pos to end.
func (t *tokenizer) lines(pos, end token.Pos, kind TokenKind) {
	from, to := int(pos)-t.tok.Base(), min(int(end)-t.tok.Base(), len(t.content))

	for from < to {
		line, _, _ := strings.Cut(string(t.content[from:to]), "\n")
		t.add(t.tok.Pos(from), len(strings.TrimSuffix(line, "\r")), kind, 0)
		from += len(line) + 1
	}
}

// keyword adds the keyword at pos.
func (t *tokenizer) keyword(pos token.Pos, keyword token.Token) {
	t.add(pos, len(keyword.String()), keywordToken, 0)
}

func (t *tokenizer) operator(pos token.Pos, operator token.Token) {
	t.add(pos, len(operator.String()), operatorToken, 0)
}

// between adds the keyword written between from and to, whose place the tree
// does not keep.
func (t *tokenizer) between(from, to token.Pos, keyword token.Token) {
	if !from.IsValid() || from > to {
		return
	}

	start, end := int(from)-t.tok.Base(), min(int(to)-t.tok.Base(), len(t.content))
	if start > end {
		return
	}

	i := strings.Index(string(t.content[start:end]), keyword.String())
	if i >= 0 {
		t.keyword(from+token.Pos(i), keyword)
	}
}

func (t *tokenizer) walk(ctx context.Context) error {
	t.keyword(t.file.Package, token.PACKAGE)
	t.add(t.file.Name.NamePos, len(t.file.Name.Name), namespaceToken, 0)

	for _, decl := range t.file.Decls {
		if int(decl.End())-t.tok.Base() <= t.from || int(decl.Pos())-t.tok.Base() >= t.to {
			continue
		}

		err := ctx.Err()
		if err != nil {
			return err
		}

		ast.Inspect(decl, t.inspect)
	}

	return nil
}

func (t *tokenizer) inspect(node ast.Node) bool {
	if node == nil {
		t.stack = t.stack[:len(t.stack)-1]
		return false
	}

	switch n := node.(type) {
	case *ast.BadDecl, *ast.BadExpr, *ast.BadStmt, *ast.Comment, *ast.CommentGroup:
		return false
	case *ast.ImportSpec:
		t.importSpec(n)
		return false
	case *ast.BasicLit:
		t.literal(n)
	case *ast.Ident:
		t.ident(n)
	case ast.Stmt:
		t.statement(n)
	default:
		t.other(n)
	}

	t.stack = append(t.stack, node)

	return true
}

func (t *tokenizer) statement(node ast.Stmt) {
	switch n := node.(type) {
	case *ast.AssignStmt:
		t.operator(n.TokPos, n.Tok)
	case *ast.BranchStmt:
		t.keyword(n.TokPos, n.Tok)
	case *ast.CaseClause:
		t.keyword(n.Case, clauseKeyword(n.List == nil))
	case *ast.CommClause:
		t.keyword(n.Case, clauseKeyword(n.Comm == nil))
	case *ast.DeferStmt:
		t.keyword(n.Defer, token.DEFER)
	case *ast.ForStmt:
		t.keyword(n.For, token.FOR)
	case *ast.GoStmt:
		t.keyword(n.Go, token.GO)
	case *ast.IfStmt:
		t.keyword(n.If, token.IF)

		if n.Else != nil {
			t.between(n.Body.End(), n.Else.Pos(), token.ELSE)
		}
	case *ast.IncDecStmt:
		t.operator(n.TokPos, n.Tok)
	case *ast.RangeStmt:
		t.keyword(n.For, token.FOR)
		t.between(max(n.TokPos, n.For), n.X.Pos(), token.RANGE)
	case *ast.ReturnStmt:
		t.keyword(n.Return, token.RETURN)
	case *ast.SelectStmt:
		t.keyword(n.Select, token.SELECT)
	case *ast.SendStmt:
		t.operator(n.Arrow, token.ARROW)
	case *ast.SwitchStmt:
		t.keyword(n.Switch, token.SWITCH)
	case *ast.TypeSwitchStmt:
		t.keyword(n.Switch, token.SWITCH)
	}
}

func clauseKeyword(isDefault bool) token.Token {
	if isDefault {
		return token.DEFAULT
	}

	return token.CASE
}

// other adds the tokens of the expressions and declarations that have some.
func (t *tokenizer) other(node ast.Node) {
	switch n := node.(type) {
	case *ast.GenDecl:
		t.keyword(n.TokPos, n.Tok)
	case *ast.BinaryExpr:
		t.operator(n.OpPos, n.Op)
	case *ast.UnaryExpr:
		t.operator(n.OpPos, n.Op)
	case *ast.StarExpr:
		t.operator(n.Star, token.MUL)
	case *ast.CallExpr:
		t.operator(n.Ellipsis, token.ELLIPSIS)
	case *ast.Ellipsis:
		t.operator(n.Ellipsis, token.ELLIPSIS)
	case *ast.FuncType:
		t.keyword(n.Func, token.FUNC)
	case *ast.InterfaceType:
		t.keyword(n.Interface, token.INTERFACE)
	case *ast.StructType:
		t.keyword(n.Struct, token.STRUCT)
	case *ast.MapType:
		t.keyword(n.Map, token.MAP)
	case *ast.ChanType:
		switch n.Arrow {
		case token.NoPos:
			t.keyword(n.Begin, token.CHAN)
		case n.Begin:
			t.operator(n.Arrow, token.ARROW)
			t.between(n.Begin, n.Value.Pos(), token.CHAN)
		default:
			t.keyword(n.Begin, token.CHAN)
			t.operator(n.Arrow, token.ARROW)
		}
	case *ast.TypeAssertExpr:
		if n.Type == nil {
			t.between(n.Lparen, n.Rparen, token.TYPE)
		}
	}
}

func (t *tokenizer) importSpec(spec *ast.ImportSpec) {
	if spec.Name != nil {
		if spec.Name.Name != "_" && spec.Name.Name != "." {
			t.add(spec.Name.Pos(), len(spec.Name.Name), namespaceToken, 0)
		}

		return
	}

	// The part of the path that is the package's name stands for its declaration.
	name := t.info.PkgNameOf(spec)
	if name == nil {
		return
	}

	i := strings.LastIndex(spec.Path.Value, name.Imported().Name())
	if i >= 0 {
		t.add(spec.Path.Pos()+token.Pos(i), len(name.Imported().Name()), namespaceToken, 0)
	}
}

func (t *tokenizer) literal(lit *ast.BasicLit) {
	switch {
	case lit.Kind != token.STRING:
		t.add(lit.Pos(), len(lit.Value), numberToken, 0)
	case strings.Contains(lit.Value, "\n"):
		t.lines(lit.Pos(), lit.End(), stringToken)
	case !t.isFormat(lit):
		t.add(lit.Pos(), len(lit.Value), stringToken, 0)
	default:
		done := 0

		for _, at := range verb.FindAllStringIndex(lit.Value, -1) {
			if lit.Value[at[1]-1] == '%' {
				continue
			}

			t.add(lit.Pos()+token.Pos(done), at[0]-done, stringToken, 0)
			t.add(lit.Pos()+token.Pos(at[0]), at[1]-at[0], stringToken, formatModifier)
			done = at[1]
		}

		t.add(lit.Pos()+token.Pos(done), len(lit.Value)-done, stringToken, 0)
	}
}

// isFormat reports whether lit is the format of the call around it.
func (t *tokenizer) isFormat(lit *ast.BasicLit) bool {
	if len(t.stack) == 0 {
		return false
	}

	call, ok := t.stack[len(t.stack)-1].(*ast.CallExpr)

	return ok && t.formatOf(call) == lit
}

func (t *tokenizer) ident(id *ast.Ident) {
	var (
		kind      TokenKind
		modifiers uint32
		known     bool
	)

	obj := t.info.Defs[id]

	switch {
	case obj != nil:
		kind, modifiers = objectToken(obj)
		modifiers |= definitionModifier
	case t.info.Uses[id] != nil:
		kind, modifiers = objectToken(t.info.Uses[id])
	default:
		kind, modifiers, known = t.unresolved(id)
		if !known {
			return
		}
	}

	if t.shadows(id) {
		modifiers |= shadowingModifier
	}

	t.add(id.Pos(), len(id.Name), kind, modifiers)
}

func objectToken(obj gotypes.Object) (TokenKind, uint32) {
	modifiers := typeModifiers(obj.Type())
	if obj.Pkg() == nil {
		modifiers |= defaultLibraryModifier
	}

	switch obj := obj.(type) {
	case *gotypes.PkgName:
		return namespaceToken, modifiers
	case *gotypes.Builtin:
		return functionToken, modifiers
	case *gotypes.Func:
		if obj.Signature().Recv() != nil {
			return methodToken, modifiers
		}

		return functionToken, modifiers
	case *gotypes.TypeName:
		_, param := gotypes.Unalias(obj.Type()).(*gotypes.TypeParam)
		if param {
			return typeParameterToken, modifiers
		}

		return typeToken, modifiers
	case *gotypes.Const, *gotypes.Nil:
		return variableToken, modifiers | readonlyModifier
	case *gotypes.Label:
		return labelToken, modifiers
	case *gotypes.Var:
		switch obj.Kind() {
		case gotypes.PackageVar:
			return variableToken, modifiers | staticModifier
		case gotypes.RecvVar, gotypes.ParamVar:
			return parameterToken, modifiers
		case gotypes.FieldVar:
			return propertyToken, modifiers
		}
	}

	return variableToken, modifiers
}

// typeModifiers names the outermost part of the type t.
func typeModifiers(t gotypes.Type) uint32 {
	if t == nil {
		return 0
	}

	_, param := gotypes.Unalias(t).(*gotypes.TypeParam)
	if param {
		return 0
	}

	switch t := t.Underlying().(type) {
	case *gotypes.Interface:
		return interfaceModifier
	case *gotypes.Struct:
		return structModifier
	case *gotypes.Signature:
		return signatureModifier
	case *gotypes.Pointer:
		return pointerModifier
	case *gotypes.Array:
		return arrayModifier
	case *gotypes.Map:
		return mapModifier
	case *gotypes.Slice:
		return sliceModifier
	case *gotypes.Chan:
		return chanModifier
	case *gotypes.Basic:
		switch {
		// As gopls has it, the untyped string and bool are neither.
		case t.Kind() == gotypes.String:
			return stringModifier
		case t.Kind() == gotypes.Bool:
			return boolModifier
		case t.Kind() == gotypes.UnsafePointer:
			return pointerModifier
		case t.Info()&gotypes.IsNumeric != 0:
			return numberModifier
		}
	}

	return 0
}

// shadows reports whether id declares a name that an outer scope also has.
func (t *tokenizer) shadows(id *ast.Ident) bool {
	obj, defines := t.info.Defs[id]

	switch {
	case !defines:
		return false
	case obj != nil:
		scope := obj.Parent()
		if scope == nil || scope.Parent() == nil {
			return false
		}

		_, outer := scope.Parent().LookupParent(id.Name, id.Pos())
		if outer == nil || t.unseen(outer, id) {
			return false
		}

		for i, n := range slices.Backward(t.stack) {
			_, ok := n.(*ast.FuncType)
			if !ok || i == 0 {
				continue
			}

			// A parameter of a type without a body cannot be used.
			switch t.stack[i-1].(type) {
			case *ast.FuncDecl, *ast.FuncLit:
				return true
			}

			return false
		}

		return true
	}

	// The x of "switch x := y.(type)".
	for _, n := range slices.Backward(t.stack) {
		stmt, ok := n.(*ast.TypeSwitchStmt)
		if !ok {
			continue
		}

		assign, ok := stmt.Assign.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) == 0 || assign.Lhs[0] != ast.Expr(id) || t.info.Scopes[stmt] == nil {
			return false
		}

		outer, _ := t.info.Scopes[stmt].LookupParent(id.Name, id.Pos())

		return outer != nil
	}

	return false
}

// unseen reports whether obj is declared by a test file and id is in none,
// which is built without it.
func (t *tokenizer) unseen(obj gotypes.Object, id *ast.Ident) bool {
	test := func(pos token.Pos) bool {
		return pos.IsValid() && strings.HasSuffix(t.fset.File(pos).Name(), "_test.go")
	}

	return test(obj.Pos()) && !test(id.Pos())
}

// unresolved guesses from where id stands what it is, for a name that means
// nothing yet.
func (t *tokenizer) unresolved(id *ast.Ident) (TokenKind, uint32, bool) {
	if len(t.stack) == 0 {
		return 0, 0, false
	}

	switch parent := t.stack[len(t.stack)-1].(type) {
	case *ast.Ellipsis, *ast.MapType:
		return typeToken, 0, true
	case *ast.ArrayType:
		if id == parent.Len {
			return variableToken, 0, true
		}

		return typeToken, 0, true
	case *ast.CallExpr:
		if id == parent.Fun {
			return functionToken, 0, true
		}
	case *ast.SelectorExpr:
		if len(t.stack) > 1 && id == parent.Sel {
			call, ok := t.stack[len(t.stack)-2].(*ast.CallExpr)
			if ok && call.Fun == ast.Expr(parent) {
				return functionToken, 0, true
			}
		}
	case *ast.TypeAssertExpr:
		if id == parent.Type {
			return typeToken, 0, true
		}
	case *ast.ValueSpec:
		if slices.Contains(parent.Names, id) {
			return variableToken, definitionModifier, true
		}

		if id == parent.Type {
			return typeToken, 0, true
		}
	case *ast.AssignStmt:
		if parent.Tok == token.DEFINE && slices.Contains(parent.Lhs, ast.Expr(id)) {
			return variableToken, definitionModifier, true
		}
	case *ast.RangeStmt:
		if parent.Tok == token.DEFINE {
			return variableToken, definitionModifier, true
		}
	case *ast.TypeSpec:
		if id == parent.Type {
			return typeToken, 0, true
		}

		return typeToken, definitionModifier, true
	case *ast.Field:
		if id == parent.Type {
			return typeToken, 0, true
		}
	case *ast.FuncDecl:
		return functionToken, definitionModifier, true
	case *ast.LabeledStmt:
		return labelToken, definitionModifier, id == parent.Label
	case *ast.BranchStmt:
		return labelToken, 0, true
	case *ast.CompositeLit:
		if id == parent.Type {
			return typeToken, 0, true
		}
	}

	return variableToken, 0, true
}

// packageImports returns the package names the files of the package in dir
// import under, without those that two files mean differently by.
func (t *tokenizer) packageImports(dir string) map[string]*gotypes.PkgName {
	files := []*ast.File{t.file}

	pkg := t.view.Workspace.Packages[dir]
	if pkg != nil && t.dep == nil {
		for _, f := range pkg.Files {
			if f.AST != nil {
				files = append(files, f.AST)
			}
		}
	}

	out := make(map[string]*gotypes.PkgName)

	for _, f := range files {
		for _, spec := range f.Imports {
			name := t.info.PkgNameOf(spec)
			if name == nil {
				continue
			}

			known, ok := out[name.Name()]

			switch {
			case !ok:
				out[name.Name()] = name
			case known != nil && known.Imported() != name.Imported():
				out[name.Name()] = nil
			}
		}
	}

	return out
}

var docLink = regexp.MustCompile(`\[\*?([\pL_][\pL_0-9]*(?:\.[\pL_][\pL_0-9]*){0,2})\]`)

// comments adds the comments in range, their doc links and compiler directives apart.
func (t *tokenizer) comments(imports map[string]*gotypes.PkgName) {
	for _, group := range t.file.Comments {
		for _, c := range group.List {
			if int(c.End())-t.tok.Base() <= t.from || int(c.Pos())-t.tok.Base() >= t.to {
				continue
			}

			if strings.HasPrefix(c.Text, "//go:") {
				t.directive(c)
				continue
			}

			t.comment(c, imports)
		}
	}
}

var directives = map[string]bool{
	"noescape": true, "uintptrescapes": true, "noinline": true, "norace": true, "nosplit": true,
	"linkname": true, "build": true, "binary-only-package": true, "embed": true,
}

func (t *tokenizer) directive(c *ast.Comment) {
	name, args, _ := strings.Cut(c.Text, " ")
	if !directives[strings.TrimPrefix(name, "//go:")] {
		t.add(c.Pos(), len(c.Text), commentToken, 0)
		return
	}

	t.add(c.Pos(), len("//"), commentToken, 0)
	t.add(c.Pos()+token.Pos(len("//")), len(name)-len("//"), namespaceToken, 0)

	if args != "" {
		t.add(c.Pos()+token.Pos(len(name)+1), len(args), commentToken, 0)
	}
}

func (t *tokenizer) comment(c *ast.Comment, imports map[string]*gotypes.PkgName) {
	// The comment's text has no carriage returns, the file's may.
	at := int(c.Pos()) - t.tok.Base()

	for at < len(t.content) && at < int(c.End())-t.tok.Base()+strings.Count(c.Text, "\n") {
		line, _, _ := strings.Cut(string(t.content[at:]), "\n")
		next := at + len(line) + 1
		line = strings.TrimSuffix(line, "\r")

		if strings.HasPrefix(c.Text, "/*") {
			end := strings.Index(line, "*/")
			if end >= 0 {
				line, next = line[:end+len("*/")], len(t.content)
			}
		} else {
			next = len(t.content)
		}

		t.commentLine(t.tok.Pos(at), line, imports)
		at = next
	}
}

func (t *tokenizer) commentLine(pos token.Pos, line string, imports map[string]*gotypes.PkgName) {
	done := 0

	for _, at := range docLinks(line) {
		name := line[at[2]:at[3]]

		objects := t.linked(name, imports)
		if len(objects) == 0 {
			continue
		}

		t.add(pos+token.Pos(done), at[2]-done, commentToken, 0)

		offset := pos + token.Pos(at[2])

		for i, part := range strings.SplitN(name, ".", len(objects)) {
			if i > 0 {
				t.add(offset, len("."), commentToken, 0)
				offset++
			}

			kind, modifiers := objectToken(objects[i])
			t.add(offset, len(part), kind, modifiers)
			offset += token.Pos(len(part))
		}

		done = at[3]
	}

	t.add(pos+token.Pos(done), len(line)-done, commentToken, 0)
}

// docLinks finds the doc links of a line: a name in brackets with punctuation,
// space or an end of the line on both sides, and no address after a colon.
func docLinks(line string) [][]int {
	delimits := func(r rune) bool { return unicode.IsPunct(r) || r == ' ' || r == '\t' }

	return slices.DeleteFunc(docLink.FindAllStringSubmatchIndex(line, -1), func(at []int) bool {
		start, end := at[0], at[1]

		before, _ := utf8.DecodeLastRuneInString(line[:start])
		if start > 0 && !delimits(before) {
			return true
		}

		if end == len(line) {
			return false
		}

		after, _ := utf8.DecodeRuneInString(line[end:])
		if !delimits(after) {
			return true
		}

		rest, colon := strings.CutPrefix(line[end:], ":")
		scheme, _, address := strings.Cut(strings.TrimSpace(rest), "://")

		return colon && address && slices.Contains([]string{"file", "ftp", "gopher", "http", "https", "mailto", "nntp"}, scheme)
	})
}

// linked returns what each part of a doc link's name stands for, or nil.
func (t *tokenizer) linked(name string, imports map[string]*gotypes.PkgName) []gotypes.Object {
	var out []gotypes.Object

	scope := t.packageScope()

	first, rest, dotted := strings.Cut(name, ".")
	if dotted && imports[first] != nil {
		out, scope, name = []gotypes.Object{imports[first]}, imports[first].Imported().Scope(), rest
	}

	if scope == nil {
		return nil
	}

	receiver, method, ok := strings.Cut(name, ".")
	if !ok {
		found := scope.Lookup(name)
		if found == nil || !found.Exported() {
			return nil
		}

		return append(out, found)
	}

	named, ok := scope.Lookup(receiver).(*gotypes.TypeName)
	if !ok {
		return nil
	}

	member, _, _ := gotypes.LookupFieldOrMethod(named.Type(), true, named.Pkg(), method)
	if member == nil {
		return nil
	}

	return append(out, named, member)
}

// packageScope is that of the file's package, or nil.
func (t *tokenizer) packageScope() *gotypes.Scope {
	file := t.info.Scopes[t.file]
	if file == nil {
		return nil
	}

	return file.Parent()
}
