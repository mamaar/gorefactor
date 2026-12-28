package refactor

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/go/ast/inspector"

	"github.com/mamaar/gorefactor/pkg/types"
)

// Declare declares the name at offset of the file at path that nothing
// declares: a variable, a function, or a method or field of a type.
func (e *DefaultEngine) Declare(ws *types.Workspace, path string, offset int) (*types.RefactoringPlan, error) {
	g := e.generator(ws)

	ev, found, err := g.at(path, offset)
	if err != nil {
		return nil, err
	}

	// The diagnostic is at the name, or at what it is selected from.
	for _, c := range slices.Backward(found) {
		switch n := c.Node().(type) {
		case *ast.SelectorExpr:
			if g.offset(n.Pos()) == offset && ev.info.Uses[n.Sel] == nil && ev.info.Selections[n] == nil {
				return g.declareMember(ev, c, n)
			}
		case *ast.Ident:
			if ev.info.Uses[n] != nil || ev.info.Defs[n] != nil {
				continue
			}

			sel, selected := c.Parent().Node().(*ast.SelectorExpr)
			if selected && sel.Sel == n {
				return g.declareMember(ev, c.Parent(), sel)
			}

			return g.declareName(ev, c, n)
		}
	}

	return nil, refuseGenerating("there is no undeclared name here")
}

// CanDeclareMember reports whether Declare may accept the selector of file at
// pos, as far as the types of its package tell. own is the import path of that
// package, and declaredHere reports whether a type of the workspace is declared
// at a position.
func CanDeclareMember(
	info *gotypes.Info, own string, file *ast.File, pos token.Pos, declaredHere func(token.Pos) bool,
) bool {
	var sel *ast.SelectorExpr

	called := map[*ast.SelectorExpr]bool{}

	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if fun, ok := n.Fun.(*ast.SelectorExpr); ok {
				called[fun] = true
			}
		case *ast.SelectorExpr:
			if n.Pos() == pos && info.Selections[n] == nil || n.Sel.Pos() == pos {
				sel = n
			}
		}

		return true
	})

	if sel == nil {
		return false
	}

	named := namedOf(info.TypeOf(sel.X))
	if named == nil || gotypes.IsInterface(named) {
		return false
	}

	obj := named.Origin().Obj()
	if obj.Pkg() == nil || !declaredHere(obj.Pos()) || !token.IsExported(sel.Sel.Name) && obj.Pkg().Path() != own {
		return false
	}

	_, structure := obj.Type().Underlying().(*gotypes.Struct)

	return structure || called[sel]
}

// calledAt returns the call of the expression at c, if it is what is called.
func calledAt(c inspector.Cursor) (*ast.CallExpr, inspector.Cursor) {
	kind, _ := c.ParentEdge()
	if kind != edge.CallExpr_Fun {
		return nil, inspector.Cursor{}
	}

	call, _ := c.Parent().Node().(*ast.CallExpr)

	return call, c.Parent()
}

// usedAs returns the type that the code around the expression at c asks of it,
// or nil.
func usedAs(info *gotypes.Info, c inspector.Cursor) gotypes.Type {
	want := expectedType(info, c)
	if want != nil {
		return known(want)
	}

	kind, i := c.ParentEdge()

	switch p := c.Parent().Node().(type) {
	case *ast.BinaryExpr:
		if p.Op == token.LAND || p.Op == token.LOR {
			return gotypes.Typ[gotypes.Bool]
		}

		other := p.X
		if kind == edge.BinaryExpr_X {
			other = p.Y
		}

		return known(info.TypeOf(other))
	case *ast.UnaryExpr:
		if p.Op == token.NOT {
			return gotypes.Typ[gotypes.Bool]
		}
	case *ast.IfStmt, *ast.ForStmt:
		return gotypes.Typ[gotypes.Bool]
	case *ast.IncDecStmt:
		return gotypes.Typ[gotypes.Int]
	case *ast.AssignStmt:
		if len(p.Lhs) != len(p.Rhs) {
			return nil
		}

		if kind == edge.AssignStmt_Lhs {
			return known(info.TypeOf(p.Rhs[i]))
		}

		return known(info.TypeOf(p.Lhs[i]))
	}

	return nil
}

// known returns t, the default type of an untyped constant, or nil for a type
// that is not known.
func known(t gotypes.Type) gotypes.Type {
	if t == nil {
		return nil
	}

	t = gotypes.Default(t)

	basic, ok := t.(*gotypes.Basic)
	if ok && (basic.Kind() == gotypes.Invalid || basic.Kind() == gotypes.UntypedNil) {
		return nil
	}

	_, tuple := t.(*gotypes.Tuple)
	if tuple {
		return nil
	}

	return t
}

// resultsAsked returns the types that the code around call asks it to give.
// Where nothing says, a value is any.
func resultsAsked(info *gotypes.Info, call inspector.Cursor) []gotypes.Type {
	anything := gotypes.Universe.Lookup("any").Type()
	or := func(t gotypes.Type) gotypes.Type {
		if t == nil {
			return anything
		}

		return t
	}

	switch p := call.Parent().Node().(type) {
	case *ast.ExprStmt, *ast.GoStmt, *ast.DeferStmt:
		return nil
	case *ast.ReturnStmt:
		sig := signatureAround(info, call)
		if len(p.Results) == 1 && sig != nil && sig.Results().Len() > 1 {
			var out []gotypes.Type
			for v := range sig.Results().Variables() {
				out = append(out, v.Type())
			}

			return out
		}
	case *ast.ValueSpec:
		if len(p.Values) == 1 && len(p.Names) > 1 {
			return slices.Repeat([]gotypes.Type{or(known(info.TypeOf(p.Type)))}, len(p.Names))
		}
	case *ast.AssignStmt:
		if len(p.Rhs) == 1 && len(p.Lhs) > 1 {
			var out []gotypes.Type

			for _, l := range p.Lhs {
				t := known(info.TypeOf(l))

				// The names that nearly always have one type.
				if id, isName := l.(*ast.Ident); t == nil && isName {
					switch id.Name {
					case "err":
						t = gotypes.Universe.Lookup("error").Type()
					case "ok":
						t = gotypes.Typ[gotypes.Bool]
					}
				}

				out = append(out, or(t))
			}

			return out
		}
	}

	return []gotypes.Type{or(usedAs(info, call))}
}

// parameters writes what call passes as the parameters of the function it
// calls, named after the arguments, none of them one of taken.
func parameters(info *gotypes.Info, call *ast.CallExpr, imports *interfaceImports, taken map[string]bool) (string, error) {
	var args []gotypes.Type

	var names []string

	for _, a := range call.Args {
		t := info.TypeOf(a)

		tuple, ok := t.(*gotypes.Tuple)
		if ok {
			for v := range tuple.Variables() {
				args, names = append(args, v.Type()), append(names, "")
			}

			continue
		}

		if basic, isBasic := t.(*gotypes.Basic); isBasic && basic.Kind() == gotypes.UntypedNil {
			t = gotypes.Universe.Lookup("any").Type()
		}

		if known(t) == nil {
			return "", refuseGenerating("the type of %s is not known", gotypes.ExprString(a))
		}

		args, names = append(args, known(t)), append(names, nameOfValue(a))
	}

	texts := make([]string, len(args))

	for i, t := range args {
		text, err := typeText(t, imports)
		if err != nil {
			return "", err
		}

		if call.Ellipsis.IsValid() && i == len(args)-1 {
			text = "..." + strings.TrimPrefix(text, "[]")
		}

		texts[i] = text
	}

	// The names come after the types, which they must not hide.
	for _, name := range imports.names {
		taken[name] = true
	}

	for i, name := range names {
		if name == "" || name == "_" || token.IsKeyword(name) || gotypes.Universe.Lookup(name) != nil {
			name = "arg"
		}

		name = unused(name, taken)
		taken[name] = true
		texts[i] = name + " " + texts[i]
	}

	return strings.Join(texts, ", "), nil
}

// nameOfValue returns what a parameter that takes a is called.
func nameOfValue(a ast.Expr) string {
	switch a := ast.Unparen(a).(type) {
	case *ast.Ident:
		return a.Name
	case *ast.SelectorExpr:
		first, size := utf8.DecodeRuneInString(a.Sel.Name)
		return string(unicode.ToLower(first)) + a.Sel.Name[size:]
	case *ast.UnaryExpr:
		return nameOfValue(a.X)
	}

	return ""
}

// signatureText writes the parameters and results of the function that call
// asks for.
func (g *generator) signatureText(
	ev *evaluator, call *ast.CallExpr, at inspector.Cursor, imports *interfaceImports, taken map[string]bool,
) (string, error) {
	var results []string

	for _, t := range resultsAsked(ev.info, at) {
		text, err := typeText(t, imports)
		if err != nil {
			return "", err
		}

		results = append(results, text)
	}

	params, err := parameters(ev.info, call, imports, taken)
	if err != nil {
		return "", err
	}

	text := "(" + params + ")"

	switch len(results) {
	case 0:
	case 1:
		text += " " + results[0]
	default:
		text += " (" + strings.Join(results, ", ") + ")"
	}

	return text, nil
}

// endOfDecl returns where a declaration is written after the one at c.
func (g *generator) endOfDecl(ev *evaluator, c inspector.Cursor) int {
	for {
		if _, ok := c.Parent().Node().(*ast.File); ok {
			break
		}

		c = c.Parent()
	}

	end := g.offset(c.Node().End())
	if i := bytes.IndexByte(ev.file.OriginalContent[end:], '\n'); i >= 0 {
		return end + i
	}

	return len(ev.file.OriginalContent)
}

func (g *generator) declareName(ev *evaluator, c inspector.Cursor, id *ast.Ident) (*types.RefactoringPlan, error) {
	if id.Name == "_" {
		return nil, refuseGenerating("there is nothing to declare for _")
	}

	imports := g.importsOf(ev.pkg, ev.file)

	call, at := calledAt(c)
	if call != nil {
		err := refuseDeclaredInLeftOut(g.ws, ev.file, "", id.Name)
		if err != nil {
			return nil, err
		}

		sig, err := g.signatureText(ev, call, at, imports, map[string]bool{})
		if err != nil {
			return nil, err
		}

		g.insert(ev.file, g.endOfDecl(ev, c), fmt.Sprintf("\n\nfunc %s%s {\n\t%s\n}", id.Name, sig, unimplemented), "Declare "+id.Name)

		return g.planForType("declaring the function "+id.Name, ev.pkg)
	}

	// x = v declares x where it stands.
	assign, ok := c.Parent().Node().(*ast.AssignStmt)
	if ok && assign.Tok == token.ASSIGN && len(assign.Lhs) == 1 && assign.Lhs[0] == id && inStmtList(c.Parent()) && !addsTo(c) {
		at := g.offset(assign.TokPos)
		g.changes = append(g.changes, types.Change{
			File: ev.file.Path, Start: at, End: at + 1, OldText: "=", NewText: ":=", Description: "Declare " + id.Name,
		})

		return g.plan("declaring the variable " + id.Name)
	}

	t := usedAs(ev.info, c)
	if t == nil {
		return nil, refuseGenerating("nothing says what type %s has", id.Name)
	}

	text, err := typeText(t, imports)
	if err != nil {
		return nil, err
	}

	declaration := "var " + id.Name + " " + text
	// A name of the package can give other names of it their type, which the
	// packages that see it have to compile with.
	var packageLevel bool

	for s := before(c); ; s = s.Parent() {
		if _, ok := s.Parent().Node().(*ast.File); ok {
			err := refuseDeclaredInLeftOut(g.ws, ev.file, "", id.Name)
			if err != nil {
				return nil, err
			}

			g.insert(ev.file, g.endOfDecl(ev, c), "\n\n"+declaration, "Declare "+id.Name)

			packageLevel = true

			break
		}

		if inStmtList(s) {
			start := g.commentedFrom(ev.file, g.offset(s.Node().Pos()))
			line := bytes.LastIndexByte(ev.file.OriginalContent[:start], '\n') + 1
			before := ev.file.OriginalContent[line:start]
			indent := before[:len(before)-len(bytes.TrimLeft(before, " \t"))]
			g.insert(ev.file, start, declaration+"\n"+string(indent), "Declare "+id.Name)

			break
		}
	}

	if packageLevel {
		return g.planForType("declaring the variable "+id.Name, ev.pkg)
	}

	return g.plan("declaring the variable " + id.Name)
}

// addsTo reports whether the statement gives the name at c a value made of the
// one it has.
func addsTo(c inspector.Cursor) bool {
	id := c.Node().(*ast.Ident)

	switch p := c.Parent().Node().(type) {
	case *ast.IncDecStmt:
		return true
	case *ast.AssignStmt:
		if !slices.Contains(p.Lhs, ast.Expr(id)) || p.Tok == token.DEFINE {
			return false
		}

		return p.Tok != token.ASSIGN || slices.ContainsFunc(p.Rhs, func(value ast.Expr) bool {
			found := false

			ast.Inspect(value, func(n ast.Node) bool {
				other, ok := n.(*ast.Ident)
				found = found || ok && other.Name == id.Name

				return !found
			})

			return found
		})
	}

	return false
}

// before returns what the declaration of the name at c is written before: its
// statement, or for one that is added to, the outermost loop around it, which
// would else start it from zero each time.
func before(c inspector.Cursor) inspector.Cursor {
	if !addsTo(c) {
		return c
	}

	out := c
	for loop := range c.Enclosing((*ast.ForStmt)(nil), (*ast.RangeStmt)(nil)) {
		out = loop
	}

	if _, labelled := out.Parent().Node().(*ast.LabeledStmt); labelled {
		return out.Parent()
	}

	return out
}

// commentedFrom returns where the comment above the statement at offset of file
// starts, or offset.
func (g *generator) commentedFrom(file *types.File, offset int) int {
	line := g.ws.FileSet.File(file.AST.FileStart).Line
	above := line(file.AST.FileStart+token.Pos(offset)) - 1

	for _, comment := range slices.Backward(file.AST.Comments) {
		start := g.offset(comment.Pos())
		if _, _, alone := g.ownLine(file, start); alone && line(comment.End()) == above {
			return start
		}
	}

	return offset
}

// declareMember declares what sel, at c, selects: a method when it is called,
// and else a field.
func (g *generator) declareMember(ev *evaluator, c inspector.Cursor, sel *ast.SelectorExpr) (*types.RefactoringPlan, error) {
	name := sel.Sel.Name

	x := ev.info.Types[sel.X]

	named := namedOf(x.Type)
	if x.Type == nil || named == nil || name == "_" {
		return nil, refuseGenerating("%s cannot be declared: it is selected from no type of the workspace", name)
	}

	obj := named.Origin().Obj()

	if gotypes.IsInterface(named) {
		return nil, refuseGenerating("%s is an interface", obj.Name())
	}

	decls, err := g.receiverDecls(obj)
	if err != nil {
		return nil, err
	}

	imports := g.importsOf(decls.pkg, decls.file)

	if !token.IsExported(name) && decls.pkg.Path != ev.pkg.Path {
		return nil, refuseGenerating("%s is unexported: only %s could use it", name, decls.pkg.ImportPath)
	}

	err = refuseDeclaredInLeftOut(g.ws, decls.file, obj.Name(), name)
	if err != nil {
		return nil, err
	}

	call, at := calledAt(c)
	if call == nil {
		return g.declareField(ev, c, obj, decls, imports, name)
	}

	taken := map[string]bool{}

	sig, err := g.signatureText(ev, call, at, imports, taken)
	if err != nil {
		return nil, err
	}

	// A method of an expression that is a type takes the receiver first.
	if x.IsType() {
		return nil, refuseGenerating("%s is called on the type, not on a value", name)
	}

	receiver, pointer := decls.receiver(obj, nil, taken)

	g.insert(decls.file, decls.after,
		fmt.Sprintf("\n\nfunc (%s %s) %s%s {\n\t%s\n}", receiver, receiverText(obj, pointer), name, sig, unimplemented),
		"Declare the method "+name)

	return g.planForType("declaring the method "+name, decls.pkg)
}

func (g *generator) declareField(
	ev *evaluator, c inspector.Cursor, obj *gotypes.TypeName, decls *receiverDecls, imports *interfaceImports, name string,
) (*types.RefactoringPlan, error) {
	structure, ok := decls.spec.Type.(*ast.StructType)
	if !ok {
		return nil, refuseGenerating("%s is no struct, so it cannot have a field", obj.Name())
	}

	t := usedAs(ev.info, c)
	if t == nil {
		return nil, refuseGenerating("nothing says what type %s has", name)
	}

	text, err := typeText(t, imports)
	if err != nil {
		return nil, err
	}

	closing := g.offset(structure.Fields.Closing)
	field := "\t" + name + " " + text + "\n"

	if before := bytes.TrimRight(decls.file.OriginalContent[:closing], " \t"); !bytes.HasSuffix(before, []byte("\n")) {
		field = "\n" + field

		if len(structure.Fields.List) > 0 {
			field = ";" + field
		}
	}

	g.insert(decls.file, closing, field, "Declare the field "+name)

	return g.planForType("declaring the field "+name, decls.pkg)
}
