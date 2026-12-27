package staticcheck

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
)

// The QF checks, which point at rewrites that keep the meaning.
var (
	QF1001 = newCheck("QF1001", "negations that De Morgan's law can push inwards", deMorgan)
	QF1002 = newCheck("QF1002", "switches that compare one value in every case", taggedSwitch)
	QF1003 = newCheck("QF1003", "if-else chains that compare one value", taggedChain)
	QF1004 = newCheck("QF1004", "calls that replace or split without a limit", unlimited)
	QF1006 = newCheck("QF1006", "loops that start by breaking on their condition", liftedCondition)
	QF1008 = newCheck("QF1008", "embedded fields that a selector need not name", embeddedSelector)
	QF1011 = newCheck("QF1011", "declarations whose type the value already gives", redundantType(false))
	QF1012 = newCheck("QF1012", "writes of a formatted string", writtenSprintf)
)

func deMorgan(pass *analysis.Pass, n ast.Node) {
	not, ok := n.(*ast.UnaryExpr)
	if !ok || not.Op != token.NOT {
		return
	}

	inner, ok := ast.Unparen(not.X).(*ast.BinaryExpr)
	if !ok || comparesFloats(pass, inner) {
		return
	}

	pass.Reportf(not.Pos(), "could apply De Morgan's law")
}

// comparesFloats reports whether e holds a comparison with a float in it: NaN is
// neither less nor greater, so such a comparison cannot be turned around.
func comparesFloats(pass *analysis.Pass, e ast.Expr) bool {
	found := false

	ast.Inspect(e, func(n ast.Node) bool {
		if b, ok := n.(*ast.BinaryExpr); ok && isComparison(b.Op) {
			found = found || hasFloat(pass, b)
		}

		return !found
	})

	return found
}

func isComparison(op token.Token) bool {
	switch op {
	case token.EQL, token.NEQ, token.LSS, token.GTR, token.LEQ, token.GEQ:
		return true
	}

	return false
}

func hasFloat(pass *analysis.Pass, e ast.Expr) bool {
	found := false

	ast.Inspect(e, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok {
			tv := pass.TypesInfo.Types[e]
			if tv.Type != nil {
				b, ok := tv.Type.Underlying().(*types.Basic)
				found = found || ok && b.Info()&(types.IsFloat|types.IsComplex) != 0
			}

			found = found || tv.Value != nil && tv.Value.Kind() == constant.Float
		}

		return !found
	})

	return found
}

func taggedSwitch(pass *analysis.Pass, n ast.Node) {
	s, ok := n.(*ast.SwitchStmt)
	if !ok || s.Tag != nil {
		return
	}

	var conditions []ast.Expr
	for _, clause := range s.Body.List {
		conditions = append(conditions, clause.(*ast.CaseClause).List...)
	}

	if value, ok := sharedValue(pass.TypesInfo, conditions); ok {
		pass.Reportf(s.Pos(), "could use tagged switch on %s", value)
	}
}

// sharedValue returns the value that every one of the conditions compares, if
// a switch can name what they compare it with.
func sharedValue(info *types.Info, conditions []ast.Expr) (string, bool) {
	shared := ""

	if repeatsConstant(info, conditions) {
		return "", false
	}

	for _, c := range conditions {
		value, ok := comparedWith(c)
		if !ok || shared != "" && value != shared {
			return "", false
		}

		shared = value
	}

	return shared, shared != ""
}

// repeatsConstant reports whether the comparisons of conditions name a constant
// twice, which the cases of a switch may not.
func repeatsConstant(info *types.Info, conditions []ast.Expr) bool {
	seen := make(map[string]bool)
	repeated := false

	for _, c := range conditions {
		ast.Inspect(c, func(n ast.Node) bool {
			if b, ok := n.(*ast.BinaryExpr); ok && b.Op == token.EQL {
				if v := info.Types[b.Y].Value; v != nil {
					repeated = repeated || seen[v.ExactString()]
					seen[v.ExactString()] = true
				}
			}

			return true
		})
	}

	return repeated
}

// taggedChain reports the if-else chains of a statement list. The ifs that
// continue a chain are in no list, so a chain is judged as a whole.
func taggedChain(pass *analysis.Pass, n ast.Node) {
	var list []ast.Stmt

	switch n := n.(type) {
	case *ast.BlockStmt:
		list = n.List
	case *ast.CaseClause:
		list = n.Body
	case *ast.CommClause:
		list = n.Body
	}

	for _, stmt := range list {
		if first, ok := stmt.(*ast.IfStmt); ok {
			checkChain(pass, first)
		}
	}
}

func checkChain(pass *analysis.Pass, first *ast.IfStmt) {
	var conditions []ast.Expr

	for stmt := ast.Stmt(first); stmt != nil; {
		link, ok := stmt.(*ast.IfStmt)
		if !ok {
			if leaves(stmt) {
				return
			}

			break
		}

		if link.Init != nil || leaves(link.Body) {
			return
		}

		conditions = append(conditions, link.Cond)
		stmt = link.Else
	}

	if len(conditions) < 2 {
		return
	}

	if value, ok := sharedValue(pass.TypesInfo, conditions); ok {
		pass.Reportf(first.Pos(), "could use tagged switch on %s", value)
	}
}

// leaves reports whether s holds a break or continue, which a switch would take
// for itself.
func leaves(s ast.Stmt) bool {
	found := false

	ast.Inspect(s, func(n ast.Node) bool {
		if b, ok := n.(*ast.BranchStmt); ok {
			found = found || b.Tok == token.BREAK || b.Tok == token.CONTINUE
		}

		return !found
	})

	return found
}

// unlimitedCalls maps the functions that take a limit to what needs none, and
// to the limit's position.
var unlimitedCalls = map[string]struct {
	instead string
	limit   int
}{
	"strings.Replace":     {"strings.ReplaceAll", 3},
	"bytes.Replace":       {"bytes.ReplaceAll", 3},
	"strings.SplitN":      {"strings.Split", 2},
	"bytes.SplitN":        {"bytes.Split", 2},
	"strings.SplitAfterN": {"strings.SplitAfter", 2},
	"bytes.SplitAfterN":   {"bytes.SplitAfter", 2},
}

func unlimited(pass *analysis.Pass, n ast.Node) {
	file, ok := n.(*ast.File)
	if !ok {
		return
	}

	for _, decl := range file.Decls {
		// What replaces a call cannot be called from its own body.
		self := ""

		if fn, ok := decl.(*ast.FuncDecl); ok {
			if obj, ok := pass.TypesInfo.Defs[fn.Name].(*types.Func); ok {
				self = obj.FullName()
			}
		}

		ast.Inspect(decl, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				unlimitedCall(pass, call, self)
			}

			return true
		})
	}
}

func unlimitedCall(pass *analysis.Pass, call *ast.CallExpr, within string) {
	f, ok := unlimitedCalls[typeinfo.CalleeName(pass.TypesInfo, call)]
	if !ok || f.instead == within || len(call.Args) <= f.limit {
		return
	}

	minus, ok := ast.Unparen(call.Args[f.limit]).(*ast.UnaryExpr)
	if !ok || minus.Op != token.SUB {
		return
	}

	if one, ok := minus.X.(*ast.BasicLit); ok && one.Value == "1" {
		pass.Reportf(call.Pos(), "could use %s instead", f.instead)
	}
}

func liftedCondition(pass *analysis.Pass, n ast.Node) {
	loop, ok := n.(*ast.ForStmt)
	if !ok || loop.Init != nil || loop.Cond != nil || loop.Post != nil || len(loop.Body.List) == 0 {
		return
	}

	first, ok := loop.Body.List[0].(*ast.IfStmt)
	if !ok || first.Init != nil || first.Else != nil || len(first.Body.List) != 1 {
		return
	}

	if b, ok := first.Body.List[0].(*ast.BranchStmt); ok && b.Tok == token.BREAK && b.Label == nil {
		pass.Reportf(first.Pos(), "could lift into loop condition")
	}
}

func embeddedSelector(pass *analysis.Pass, n ast.Node) {
	outer, ok := n.(*ast.SelectorExpr)
	if !ok {
		return
	}

	inner, ok := ast.Unparen(outer.X).(*ast.SelectorExpr)
	if !ok {
		return
	}

	through, member := pass.TypesInfo.Selections[inner], pass.TypesInfo.Selections[outer]
	if through == nil || member == nil || through.Kind() != types.FieldVal || !through.Obj().(*types.Var).Embedded() {
		return
	}

	// Without the field, the name has to lead the same way.
	base := pass.TypesInfo.Types[inner.X]
	// An ambiguous name has a path but no object.
	obj, path, _ := types.LookupFieldOrMethod(base.Type, base.Addressable(), pass.Pkg, outer.Sel.Name)

	if obj != nil && slices.Equal(path, slices.Concat(through.Index(), member.Index())) {
		pass.Reportf(inner.Sel.Pos(), "could remove embedded field %q from selector", inner.Sel.Name)
	}
}

// redundantType reports variables declared with the type their values have
// anyway. A cautious check leaves alone the constant expressions, where the type
// tells the reader what an untyped value becomes.
func redundantType(cautious bool) func(*analysis.Pass, ast.Node) {
	return func(pass *analysis.Pass, n ast.Node) {
		decl, ok := n.(*ast.DeclStmt)
		if !ok {
			return
		}

		gen := decl.Decl.(*ast.GenDecl)
		if gen.Tok != token.VAR {
			return
		}

		for _, spec := range gen.Specs {
			v := spec.(*ast.ValueSpec)
			if givenByValues(pass, v, cautious) {
				pass.Reportf(v.Type.Pos(), "%s omit type %s from declaration; it will be inferred from the right-hand side",
					map[bool]string{false: "could", true: "should"}[cautious], types.ExprString(v.Type))
			}
		}
	}
}

func givenByValues(pass *analysis.Pass, v *ast.ValueSpec, cautious bool) bool {
	if v.Type == nil || len(v.Values) != len(v.Names) {
		return false
	}

	declared := pass.TypesInfo.TypeOf(v.Type)

	for i, value := range v.Values {
		if cautious && v.Names[i].Name == "_" {
			return false
		}

		// The recorded type is the one the value was converted to.
		info := &types.Info{Types: make(map[ast.Expr]types.TypeAndValue)}

		err := types.CheckExpr(pass.Fset, pass.Pkg, value.Pos(), value, info)
		if err != nil {
			return false
		}

		own := info.Types[value].Type
		if b, ok := own.(*types.Basic); ok && b.Info()&types.IsUntyped != 0 {
			// Default names rune where int32 is the same type.
			if types.Default(own) != declared || cautious && !plain(pass, value) {
				return false
			}
		} else if !types.Identical(own, declared) {
			return false
		}
	}

	return true
}

// plain reports whether e is a literal, true or false.
func plain(pass *analysis.Pass, e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.BasicLit:
		return true
	case *ast.Ident:
		obj := pass.TypesInfo.Uses[e]

		return obj == types.Universe.Lookup("true") || obj == types.Universe.Lookup("false")
	}

	return false
}

func writtenSprintf(pass *analysis.Pass, n ast.Node) {
	call, ok := n.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return
	}

	method, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return
	}

	selection := pass.TypesInfo.Selections[method]
	if selection == nil || selection.Kind() != types.MethodVal {
		return
	}

	written, form := ast.Unparen(call.Args[0]), "WriteString(%s)"

	switch method.Sel.Name {
	case "Write":
		conversion, ok := written.(*ast.CallExpr)
		if !ok || len(conversion.Args) != 1 || !pass.TypesInfo.Types[conversion.Fun].IsType() {
			return
		}

		written, form = ast.Unparen(conversion.Args[0]), "Write([]byte(%s))"
	case "WriteString":
	default:
		return
	}

	sprint, ok := written.(*ast.CallExpr)
	if !ok || !isWriter(pass, method.X) {
		return
	}

	suffix, ok := map[string]string{"fmt.Sprint": "", "fmt.Sprintf": "f", "fmt.Sprintln": "ln"}[typeinfo.CalleeName(pass.TypesInfo, sprint)]
	if !ok {
		return
	}

	pass.Reportf(call.Pos(), "Use fmt.Fprint%s(...) instead of "+form, suffix, "fmt.Sprint"+suffix+"(...)")
}

// isWriter reports whether e, or its address if it has one, is an io.Writer.
func isWriter(pass *analysis.Pass, e ast.Expr) bool {
	tv := pass.TypesInfo.Types[e]
	obj, _, _ := types.LookupFieldOrMethod(tv.Type, tv.Addressable(), pass.Pkg, "Write")

	write, ok := obj.(*types.Func)
	if !ok {
		return false
	}

	bytes := types.NewVar(token.NoPos, nil, "", types.NewSlice(types.Typ[types.Byte]))
	results := types.NewTuple(types.NewVar(token.NoPos, nil, "", types.Typ[types.Int]),
		types.NewVar(token.NoPos, nil, "", types.Universe.Lookup("error").Type()))

	return types.Identical(write.Type(), types.NewSignatureType(nil, nil, nil, types.NewTuple(bytes), results, false))
}
