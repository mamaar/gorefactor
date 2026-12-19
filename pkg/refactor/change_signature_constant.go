package refactor

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/analyzers/srctext"
	"github.com/mamaar/gorefactor/pkg/analyzers/stmtfacts"
	pkgtypes "github.com/mamaar/gorefactor/pkg/types"
)

// removedParam is the removed parameter in one of the declarations that lose it.
type removedParam struct {
	decl  *funcDecl
	ident *ast.Ident
	obj   gotypes.Object
	uses  []*ast.Ident // in the body
}

// removedArg is what a call passes for the removed parameter.
type removedArg struct {
	site analysis.CallSite
	expr ast.Expr
}

// removedArgs are the arguments the calls pass for the removed parameter.
type removedArgs struct {
	given []removedArg // in source order
	// handedOn holds the uses of the parameter that a call passes on with the
	// value it came with.
	handedOn map[*ast.Ident]bool
	calls    []*ast.CallExpr // all of them
}

// bodyConstant is a constant argument written for the body of a declaration.
type bodyConstant struct {
	text     string
	names    []string // what text refers to by name
	imports  []string // the paths of the packages it names
	operator bool     // text is a unary or binary expression
	literal  bool     // text is a string literal
	typ      gotypes.Type
}

// replaceRemovedUses gives the bodies of funcs, the functions that lose the
// parameter, the constant every call passes for it. It refuses each use when
// the calls do not all pass the same one, or a body cannot name it.
//
// Ceiling: each build configuration is judged alone, so one that has a body
// using the parameter but no call refuses the change.
func (op *ChangeSignatureOperation) replaceRemovedUses(ws *pkgtypes.Workspace, idx *analysis.ReferenceIndex, funcs []*gotypes.Func, plan *pkgtypes.RefactoringPlan) {
	params := op.removedParams(ws, funcs)
	if !slices.ContainsFunc(params, func(p removedParam) bool { return len(p.uses) > 0 }) {
		return
	}

	args := op.argsOfRemoved(idx, funcs, params)
	mismatch := constantMismatch(ws, args.given)

	for _, p := range params {
		p.uses = slices.DeleteFunc(p.uses, func(id *ast.Ident) bool { return args.handedOn[id] })
		if len(p.uses) == 0 {
			continue
		}

		why := mismatch
		if why == "" {
			why = op.writeConstant(ws, idx, p, args, plan)
		}

		if why == "" {
			continue
		}

		for _, id := range p.uses {
			op.refuse(ws, id.Pos(), fmt.Sprintf("parameter %s of %s is used in its body, and %s", p.ident.Name, p.decl.Decl.Name.Name, why))
		}
	}
}

// removedParams returns the named removed parameter of each of funcs that has a body.
func (op *ChangeSignatureOperation) removedParams(ws *pkgtypes.Workspace, funcs []*gotypes.Func) []removedParam {
	var params []removedParam

	decls := buildFuncDeclIndex(ws)

	for _, fn := range funcs {
		d := decls[canonicalFunc(fn)]
		if d == nil || d.Decl == nil || d.Decl.Body == nil {
			continue
		}

		ident := paramIdent(d.Decl, op.removedIdx)
		if ident == nil || ident.Name == "_" {
			continue
		}

		uses, ok := paramUses(d.Pkg.TypesInfo, d.Decl, ident)
		if !ok {
			op.refuse(ws, ident.Pos(), fmt.Sprintf("no type information to check whether parameter %s of %s is used", ident.Name, d.Decl.Name.Name))
			continue
		}

		params = append(params, removedParam{decl: d, ident: ident, obj: d.Pkg.TypesInfo.Defs[ident], uses: uses})
	}

	return params
}

// argsOfRemoved returns what the calls of funcs pass for the removed parameter,
// which is one of params in the body of each.
func (op *ChangeSignatureOperation) argsOfRemoved(idx *analysis.ReferenceIndex, funcs []*gotypes.Func, params []removedParam) removedArgs {
	unchanged := make(map[*ast.Ident]bool)

	for _, p := range params {
		if keepsValue(idx, p.decl.Decl, p.ident, p.obj) {
			for _, id := range p.uses {
				unchanged[id] = true
			}
		}
	}

	args := removedArgs{handedOn: make(map[*ast.Ident]bool)}

	for _, fn := range funcs {
		for _, site := range idx.CallSitesOf(fn) {
			// A call without this argument is refused or passes no variadic one.
			if op.removedIdx >= len(site.Call.Args) {
				continue
			}

			args.calls = append(args.calls, site.Call)
			arg := ast.Unparen(site.Call.Args[op.removedIdx])

			id, ok := arg.(*ast.Ident)
			if ok && unchanged[id] {
				args.handedOn[id] = true
				continue
			}

			args.given = append(args.given, removedArg{site, arg})
		}
	}

	slices.SortFunc(args.given, func(a, b removedArg) int {
		return cmp.Or(strings.Compare(a.site.File.Path, b.site.File.Path), cmp.Compare(a.expr.Pos(), b.expr.Pos()))
	})

	return args
}

// keepsValue reports whether param, declared by decl as obj, has the value it
// was passed for the whole body.
func keepsValue(idx *analysis.ReferenceIndex, decl *ast.FuncDecl, param *ast.Ident, obj gotypes.Object) bool {
	// A method called on it may have a pointer receiver.
	return !stmtfacts.AssignsBefore(decl.Body, param.Name, decl.Body.End()) &&
		!slices.ContainsFunc(idx.NonCallUsesOf(obj), func(u analysis.ValueUse) bool {
			return u.Cursor.ParentEdgeKind() == edge.SelectorExpr_X
		})
}

// constantMismatch reports why args do not all pass one constant, or "".
func constantMismatch(ws *pkgtypes.Workspace, args []removedArg) string {
	if len(args) == 0 {
		return "no call passes a constant to put in its place"
	}

	first := argumentConstant(args[0].site.Pkg.TypesInfo, args[0].expr)

	for _, a := range args {
		switch argumentConstant(a.site.Pkg.TypesInfo, a.expr) {
		case "":
			return a.describe(ws) + ", which is not a constant"
		case first:
		default:
			return args[0].describe(ws) + " but " + a.describe(ws)
		}
	}

	return ""
}

func (a removedArg) describe(ws *pkgtypes.Workspace) string {
	return fmt.Sprintf("%s:%d passes %s", a.site.File.Path, ws.FileSet.Position(a.expr.Pos()).Line, gotypes.ExprString(a.expr))
}

// writeConstant puts the constant args pass in place of each use of p, or, when
// a use needs a variable, declares p with it at the top of the body. It reports
// why neither is possible, or "".
func (op *ChangeSignatureOperation) writeConstant(
	ws *pkgtypes.Workspace, idx *analysis.ReferenceIndex, p removedParam, args removedArgs, plan *pkgtypes.RefactoringPlan,
) string {
	body := p.decl.Decl.Body

	for _, a := range args.given {
		c, ok := constantFor(ws, p.decl, a)
		if !ok {
			continue
		}

		uses := slices.DeleteFunc(idx.NonCallUsesOf(p.obj), func(u analysis.ValueUse) bool { return args.handedOn[u.Ident] })

		takes := takesConstant
		if c.typ == nil {
			takes = takesNil
		}

		replaceable := len(uses) == len(p.uses) && (c.typ == nil || gotypes.Identical(c.typ, p.obj.Type()))
		for _, u := range uses {
			inCall := slices.ContainsFunc(args.calls, func(call *ast.CallExpr) bool { return within(call, u.Pos) })
			replaceable = replaceable && !inCall && takes(u, p.obj.Type()) && !p.hidesAny(c.names, u.Pos)
		}

		if replaceable {
			plan.Changes = append(plan.Changes, p.replaceUses(ws, uses, c)...)
			op.keepImports(p.decl.File, c.imports)

			return ""
		}

		if !p.hidesAny(c.names, body.Lbrace+1) {
			plan.Changes = append(plan.Changes, op.declareRemoved(ws, p, c))
			return ""
		}
	}

	return "its body cannot name " + gotypes.ExprString(args.given[0].expr) + ", which " + args.given[0].describe(ws)
}

func within(n ast.Node, pos token.Pos) bool { return n.Pos() <= pos && pos < n.End() }

// constantFor writes the argument a for the body of d. ok is false when d's file
// cannot refer to what it names.
func constantFor(ws *pkgtypes.Workspace, d *funcDecl, a removedArg) (c bodyConstant, ok bool) {
	info := a.site.Pkg.TypesInfo
	pkg := typesPkgOf(d.Pkg, d.File)
	atFile := d.File.AST.Name.Pos() // in the file's scope, outside every function
	file := pkg.Scope().Innermost(atFile)
	base := ws.FileSet.Position(a.expr.Pos()).Offset
	text := string(a.site.File.OriginalContent[base:ws.FileSet.Position(a.expr.End()).Offset])
	ok = true

	name := func(id *ast.Ident) {
		_, found := file.LookupParent(id.Name, token.NoPos)
		ok = ok && sameDeclaration(found, info.Uses[id]) && !onlyInTests(ws, d.File, info.Uses[id])

		c.names = append(c.names, id.Name)
	}

	cut := 0 // bytes of text deleted so far

	ast.Inspect(a.expr, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			id, _ := n.X.(*ast.Ident)

			imported, isImport := info.Uses[id].(*gotypes.PkgName)
			if !isImport {
				return true
			}

			if imported.Imported().Path() != pkg.Path() {
				name(id)

				c.imports = append(c.imports, imported.Imported().Path())

				return false
			}

			start := ws.FileSet.Position(id.Pos()).Offset - base
			end := ws.FileSet.Position(n.Sel.Pos()).Offset - base
			text = text[:start-cut] + text[end-cut:]
			cut += end - start

			name(n.Sel)

			return false
		case *ast.Ident:
			name(n)
		case *ast.BinaryExpr, *ast.UnaryExpr:
			c.operator = c.operator || n == a.expr
		}

		return true
	})

	if !ok {
		return c, false
	}

	tv, err := gotypes.Eval(ws.FileSet, pkg, atFile, text)
	if err != nil {
		return c, false
	}

	lit, isLit := a.expr.(*ast.BasicLit)
	c.literal = isLit && lit.Kind == token.STRING

	c.text = text
	if !tv.IsNil() {
		c.typ = gotypes.Default(tv.Type)
	}

	return c, true
}

// sameDeclaration reports whether a and b, seen from two packages, are one
// universe or package-level declaration, or imports of one package.
func sameDeclaration(a, b gotypes.Object) bool {
	if a == nil || b == nil || a == b {
		return a != nil && a == b
	}

	aImport, aOK := a.(*gotypes.PkgName)
	bImport, bOK := b.(*gotypes.PkgName)

	if aOK || bOK {
		return aOK && bOK && aImport.Imported().Path() == bImport.Imported().Path()
	}

	packageLevel := func(o gotypes.Object) bool { return o.Pkg() != nil && o.Parent() == o.Pkg().Scope() }

	return packageLevel(a) && packageLevel(b) && a.Pkg().Path() == b.Pkg().Path()
}

// onlyInTests reports whether a test file declares obj and file is not one.
func onlyInTests(ws *pkgtypes.Workspace, file *pkgtypes.File, obj gotypes.Object) bool {
	_, isImport := obj.(*gotypes.PkgName)

	return !isImport && strings.HasSuffix(ws.FileSet.Position(obj.Pos()).Filename, "_test.go") && !strings.HasSuffix(file.Path, "_test.go")
}

// hidesAny reports whether a declaration of the function other than p gives one
// of names another meaning at pos.
func (p removedParam) hidesAny(names []string, pos token.Pos) bool {
	scope := typesPkgOf(p.decl.Pkg, p.decl.File).Scope().Innermost(pos)

	return slices.ContainsFunc(names, func(name string) bool {
		_, obj := scope.LookupParent(name, pos)
		return obj != nil && obj != p.obj && within(p.decl.Decl, obj.Pos())
	})
}

// takesConstant reports whether the value of type typ read at u can be replaced
// by a constant of that type and the code still does the same. Arithmetic and
// conversions of numbers are left out: constants are computed exactly.
func takesConstant(u analysis.ValueUse, typ gotypes.Type) bool {
	basic, ok := typ.Underlying().(*gotypes.Basic)
	inexact := !ok || basic.Info()&(gotypes.IsString|gotypes.IsBoolean) == 0

	switch u.Cursor.ParentEdgeKind() {
	case edge.ReturnStmt_Results, edge.CompositeLit_Elts, edge.KeyValueExpr_Value, edge.ValueSpec_Values:
		return true
	case edge.AssignStmt_Rhs:
		tok := u.Cursor.Parent().Node().(*ast.AssignStmt).Tok
		return !inexact || tok == token.ASSIGN || tok == token.DEFINE
	case edge.CallExpr_Args:
		fun := u.Pkg.TypesInfo.Types[u.Cursor.Parent().Node().(*ast.CallExpr).Fun]
		return !inexact || !fun.IsType() && !fun.IsBuiltin()
	case edge.BinaryExpr_X, edge.BinaryExpr_Y, edge.IfStmt_Cond:
		return !inexact
	case edge.UnaryExpr_X:
		return u.Cursor.Parent().Node().(*ast.UnaryExpr).Op == token.NOT
	}

	return false
}

// takesNil reports whether nil can replace the value of type typ read at u with
// the same meaning: a nil pointer in an interface is not a nil interface.
func takesNil(u analysis.ValueUse, typ gotypes.Type) bool {
	dst := destinationType(u.Pkg.TypesInfo, u.Cursor)

	return dst != nil && (gotypes.IsInterface(typ) || !gotypes.IsInterface(dst))
}

// destinationType returns the type that the expression at c is assigned to, or
// nil when no declared type gives the expression its own.
func destinationType(info *gotypes.Info, c inspector.Cursor) gotypes.Type {
	kind, i := c.ParentEdge()

	switch parent := c.Parent().Node().(type) {
	case *ast.CallExpr:
		if kind == edge.CallExpr_Args && !isGenericFunc(info, parent.Fun) {
			return paramTypeOf(info, c)
		}
	case *ast.ReturnStmt:
		var fn gotypes.Type

		switch f := enclosingFunc(c).(type) {
		case *ast.FuncDecl:
			fn = info.Defs[f.Name].Type()
		case *ast.FuncLit:
			fn = info.TypeOf(f)
		}

		return fn.(*gotypes.Signature).Results().At(i).Type()
	case *ast.AssignStmt:
		if kind == edge.AssignStmt_Rhs && parent.Tok == token.ASSIGN && !isBlank(parent.Lhs[i]) {
			return info.TypeOf(parent.Lhs[i])
		}
	case *ast.ValueSpec:
		if parent.Type != nil {
			return info.TypeOf(parent.Type)
		}
	case *ast.KeyValueExpr:
		if kind == edge.KeyValueExpr_Value {
			return elementType(info, c.Parent(), parent.Key)
		}
	case *ast.CompositeLit:
		return elementType(info, c, nil)
	}

	return nil
}

// isGenericFunc reports whether fun, which a call calls, has type parameters.
func isGenericFunc(info *gotypes.Info, fun ast.Expr) bool {
	fn, ok := typeutil.Callee(info, &ast.CallExpr{Fun: fun}).(*gotypes.Func)

	return ok && fn.Signature().TypeParams().Len() > 0
}

// elementType returns the type of the element at elt, with the given key, of a
// composite literal.
func elementType(info *gotypes.Info, elt inspector.Cursor, key ast.Expr) gotypes.Type {
	lit := info.TypeOf(elt.Parent().Node().(*ast.CompositeLit)).Underlying()

	ptr, ok := lit.(*gotypes.Pointer) // the & is left out in []*T{{...}}
	if ok {
		lit = ptr.Elem().Underlying()
	}

	switch t := lit.(type) {
	case *gotypes.Struct:
		if key != nil {
			return info.TypeOf(key)
		}

		_, i := elt.ParentEdge()

		return t.Field(i).Type()
	case interface{ Elem() gotypes.Type }: // an array, slice or map
		return t.Elem()
	}

	return nil
}

// replaceUses returns the changes that put c in place of uses, joined with the
// string literals next to it.
func (p removedParam) replaceUses(ws *pkgtypes.Workspace, uses []analysis.ValueUse, c bodyConstant) []pkgtypes.Change {
	var changes []pkgtypes.Change

	joined := make(map[ast.Expr]bool)

	if c.literal {
		for _, r := range p.joinedLiterals(ws, uses, c) {
			start, _ := nodeOffsets(ws, r.Literals[0])
			_, end := nodeOffsets(ws, r.Literals[len(r.Literals)-1])

			changes = append(changes, pkgtypes.Change{
				File: p.decl.File.Path, Start: start, End: end, OldText: string(p.decl.File.OriginalContent[start:end]), NewText: r.Text,
				Description: fmt.Sprintf("Replace parameter %s with the constant every call passes, joined with the literals next to it", p.ident.Name),
			})

			for _, l := range r.Literals {
				joined[l] = true
			}
		}
	}

	for _, u := range uses {
		if !joined[u.Ident] {
			changes = append(changes, p.replaceUse(ws, u, c))
		}
	}

	return changes
}

// joinedLiterals returns the runs of string literals that uses become part of
// when the literal c takes their place.
func (p removedParam) joinedLiterals(ws *pkgtypes.Workspace, uses []analysis.ValueUse, c bodyConstant) []srctext.LiteralRun {
	content := p.decl.File.OriginalContent
	replaced := func(e ast.Expr) bool {
		return slices.ContainsFunc(uses, func(u analysis.ValueUse) bool { return u.Ident == e })
	}

	literal := func(e ast.Expr) string {
		if replaced(e) {
			return c.text
		}

		lit, ok := e.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return ""
		}

		return srctext.ExprText(ws.FileSet, content, lit)
	}

	var runs []srctext.LiteralRun

	seen := make(map[*ast.BinaryExpr]bool)

	for _, u := range uses {
		sum := concatenationOf(u)
		if sum == nil || seen[sum] {
			continue
		}

		seen[sum] = true

		for _, r := range srctext.LiteralRuns(ws.FileSet, content, sum, literal) {
			if slices.ContainsFunc(r.Literals, replaced) {
				runs = append(runs, r)
			}
		}
	}

	return runs
}

// concatenationOf returns the outermost + that u is an operand of, or nil.
func concatenationOf(u analysis.ValueUse) *ast.BinaryExpr {
	var outermost *ast.BinaryExpr

	for cur := u.Cursor.Parent(); ; cur = cur.Parent() {
		sum, ok := cur.Node().(*ast.BinaryExpr)
		if !ok || sum.Op != token.ADD {
			return outermost
		}

		outermost = sum
	}
}

func (p removedParam) replaceUse(ws *pkgtypes.Workspace, u analysis.ValueUse, c bodyConstant) pkgtypes.Change {
	text := c.text

	switch u.Cursor.Parent().Node().(type) {
	case *ast.BinaryExpr, *ast.UnaryExpr:
		if c.operator {
			text = "(" + text + ")"
		}
	}

	start, end := nodeOffsets(ws, u.Ident)

	return pkgtypes.Change{
		File: p.decl.File.Path, Start: start, End: end, OldText: u.Ident.Name, NewText: text,
		Description: fmt.Sprintf("Replace parameter %s with the constant every call passes", p.ident.Name),
	}
}

// declareRemoved returns the change that declares p as a variable with the
// value c at the top of the body.
func (op *ChangeSignatureOperation) declareRemoved(ws *pkgtypes.Workspace, p removedParam, c bodyConstant) pkgtypes.Change {
	text := p.ident.Name + " := " + c.text

	if c.typ == nil || !gotypes.Identical(c.typ, p.obj.Type()) {
		typ := p.typeExpr()
		start, end := nodeOffsets(ws, typ)
		text = "var " + p.ident.Name + " " + string(p.decl.File.OriginalContent[start:end])

		if c.typ != nil {
			text += " = " + c.text
		}

		ast.Inspect(typ, func(n ast.Node) bool {
			id, _ := n.(*ast.Ident)

			imported, ok := p.decl.Pkg.TypesInfo.Uses[id].(*gotypes.PkgName)
			if ok {
				op.keepImports(p.decl.File, []string{imported.Imported().Path()})
			}

			return true
		})
	}

	op.keepImports(p.decl.File, c.imports)

	at := ws.FileSet.Position(p.decl.Decl.Body.Lbrace).Offset + 1

	return pkgtypes.Change{
		File: p.decl.File.Path, Start: at, End: at, NewText: "\n\t" + text + "\n",
		Description: fmt.Sprintf("Replace parameter %s with a variable holding the constant every call passes", p.ident.Name),
	}
}

func (p removedParam) typeExpr() ast.Expr {
	i := slices.IndexFunc(p.decl.Decl.Type.Params.List, func(f *ast.Field) bool { return slices.Contains(f.Names, p.ident) })
	return p.decl.Decl.Type.Params.List[i].Type
}

// keepImports keeps the imports of paths in file, which the body now needs.
func (op *ChangeSignatureOperation) keepImports(file *pkgtypes.File, paths []string) {
	for _, path := range paths {
		op.keptImports = append(op.keptImports, keptImport{file.Path, path})
	}
}

// keptImport is an import the changed body uses.
type keptImport struct{ file, path string }
