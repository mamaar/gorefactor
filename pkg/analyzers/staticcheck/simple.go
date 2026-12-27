package staticcheck

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
)

// The S checks, which point at needlessly complicated code.
var (
	S1002 = newCheck("S1002", "comparisons with a boolean constant", boolComparison)
	S1017 = newCheck("S1017", "conditions around a trim or replace that does nothing without them", guardedTrim)
	S1029 = newCheck("S1029", "ranges over the runes of a converted string", runeSlice)
	S1034 = newCheck("S1034", "type switches that assert again in their cases", unboundSwitch)
	S1038 = newCheck("S1038", "prints of a formatted string", printedSprintf)
	S1039 = newCheck("S1039", "Sprint of a string alone", loneSprint)
	S1040 = newCheck("S1040", "type assertions to the type a value has", sameAssertion)
)

func boolComparison(pass *analysis.Pass, n ast.Node) {
	b, ok := n.(*ast.BinaryExpr)
	if !ok || b.Op != token.EQL && b.Op != token.NEQ || inTest(pass, b.Pos()) {
		return
	}

	value, other := pass.TypesInfo.Types[b.X].Value, b.Y
	if value == nil || value.Kind() != constant.Bool {
		value, other = pass.TypesInfo.Types[b.Y].Value, b.X
	}

	constantSide := b.X
	if other == b.X {
		constantSide = b.Y
	}

	if value == nil || value.Kind() != constant.Bool || pass.TypesInfo.Types[other].Value != nil || namesState(pass, constantSide) {
		return
	}

	if t, ok := pass.TypesInfo.TypeOf(other).Underlying().(*types.Basic); !ok || t.Info()&types.IsBoolean == 0 {
		return
	}

	simpler := types.ExprString(other)
	if constant.BoolVal(value) != (b.Op == token.EQL) {
		// "!" binds tighter than a comparison it would stand before.
		if _, binary := other.(*ast.BinaryExpr); binary {
			simpler = "(" + simpler + ")"
		}

		simpler = "!" + simpler
	} else if paren, ok := other.(*ast.ParenExpr); ok {
		simpler = types.ExprString(paren.X)
	}

	// Two negations cancel.
	pass.Reportf(b.Pos(), "should omit comparison to bool constant, can be simplified to %s", strings.TrimPrefix(simpler, "!!"))
}

// namesState reports whether e is a constant of a defined type, whose name says
// more than true or false.
func namesState(pass *analysis.Pass, e ast.Expr) bool {
	if selector, ok := e.(*ast.SelectorExpr); ok {
		e = selector.Sel
	}

	id, ok := e.(*ast.Ident)
	if !ok {
		return false
	}

	c, ok := pass.TypesInfo.Uses[id].(*types.Const)
	if !ok {
		return false
	}

	_, named := c.Type().(*types.Named)

	return named
}

func guardedTrim(pass *analysis.Pass, n ast.Node) {
	guard, ok := n.(*ast.IfStmt)
	if !ok || guard.Init != nil || guard.Else != nil || len(guard.Body.List) != 1 {
		return
	}

	test, ok := guard.Cond.(*ast.CallExpr)
	if !ok || len(test.Args) != 2 {
		return
	}

	pkg, name, _ := strings.Cut(typeinfo.CalleeName(pass.TypesInfo, test), ".")
	if pkg != "strings" && pkg != "bytes" {
		return
	}

	assign, ok := guard.Body.List[0].(*ast.AssignStmt)
	if !ok || assign.Tok != token.ASSIGN || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
		return
	}

	subject, part := test.Args[0], test.Args[1]
	if !sameSource(assign.Lhs[0], subject) {
		return
	}

	var instead string

	switch name {
	case "HasPrefix":
		instead = "TrimPrefix"
	case "HasSuffix":
		instead = "TrimSuffix"
	case "Contains":
		instead = "Replace"
	default:
		return
	}

	switch rhs := assign.Rhs[0].(type) {
	case *ast.CallExpr:
		// The call does nothing when the part is absent.
		if typeinfo.CalleeName(pass.TypesInfo, rhs) != pkg+"."+instead || !sameSource(rhs.Args[0], subject) || !sameSource(rhs.Args[1], part) {
			return
		}
	case *ast.SliceExpr:
		if name == "Contains" || rhs.Slice3 || !sameSource(rhs.X, subject) || !cuts(pass, rhs, name, subject, part) {
			return
		}
	default:
		return
	}

	pass.Reportf(guard.Pos(), "should replace this if statement with an unconditional %s.%s", pkg, instead)
}

// cuts reports whether slicing removes exactly part from the end of subject
// that test names.
func cuts(pass *analysis.Pass, slice *ast.SliceExpr, test string, subject, part ast.Expr) bool {
	if test == "HasPrefix" {
		return slice.High == nil && slice.Low != nil && isLength(pass, slice.Low, part)
	}

	if slice.Low != nil || slice.High == nil {
		return false
	}

	end, ok := slice.High.(*ast.BinaryExpr)

	return ok && end.Op == token.SUB && isLenCall(pass, end.X, subject) && isLength(pass, end.Y, part)
}

// isLength reports whether e is len(of), or the number that gives.
func isLength(pass *analysis.Pass, e, of ast.Expr) bool {
	if isLenCall(pass, e, of) {
		return true
	}

	n, s := pass.TypesInfo.Types[e].Value, pass.TypesInfo.Types[of].Value
	if n == nil || s == nil || s.Kind() != constant.String {
		return false
	}

	length, exact := constant.Int64Val(n)

	return exact && length == int64(len(constant.StringVal(s)))
}

func isLenCall(pass *analysis.Pass, e, of ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 || !sameSource(call.Args[0], of) {
		return false
	}

	fun, ok := call.Fun.(*ast.Ident)

	return ok && pass.TypesInfo.Uses[fun] == types.Universe.Lookup("len")
}

func sameSource(a, b ast.Expr) bool {
	return types.ExprString(a) == types.ExprString(b)
}

func runeSlice(pass *analysis.Pass, n ast.Node) {
	fn, ok := n.(*ast.FuncDecl)
	if !ok || fn.Body == nil {
		return
	}

	// The locals defined by converting a string, and how often each is used.
	converted := make(map[types.Object]bool)
	uses := make(map[types.Object]int)

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE && len(n.Lhs) == 1 && len(n.Rhs) == 1 && isRunesOfString(pass, n.Rhs[0]) {
				converted[pass.TypesInfo.Defs[n.Lhs[0].(*ast.Ident)]] = true
			}
		case *ast.Ident:
			uses[pass.TypesInfo.Uses[n]]++
		}

		return true
	})

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		loop, ok := n.(*ast.RangeStmt)
		if !ok || loop.Value == nil || loop.Key != nil && !isBlank(loop.Key) {
			return true
		}

		local, _ := loop.X.(*ast.Ident)
		if isRunesOfString(pass, loop.X) || local != nil && converted[pass.TypesInfo.Uses[local]] && uses[pass.TypesInfo.Uses[local]] == 1 {
			pass.Reportf(loop.Pos(), "should range over string, not []rune(string)")
		}

		return true
	})
}

func isBlank(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)

	return ok && id.Name == "_"
}

func isRunesOfString(pass *analysis.Pass, e ast.Expr) bool {
	conversion, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(conversion.Args) != 1 || !pass.TypesInfo.Types[conversion.Fun].IsType() {
		return false
	}

	slice, ok := pass.TypesInfo.TypeOf(conversion).(*types.Slice)
	if !ok || !types.Identical(slice.Elem(), types.Typ[types.Rune]) {
		return false
	}

	from, ok := pass.TypesInfo.TypeOf(conversion.Args[0]).Underlying().(*types.Basic)

	return ok && from.Info()&types.IsString != 0
}

func unboundSwitch(pass *analysis.Pass, n ast.Node) {
	s, ok := n.(*ast.TypeSwitchStmt)
	if !ok {
		return
	}

	stmt, ok := s.Assign.(*ast.ExprStmt)
	if !ok {
		return
	}

	guard := ast.Unparen(stmt.X).(*ast.TypeAssertExpr)

	value, ok := guard.X.(*ast.Ident)
	if !ok {
		return
	}

	// A variable bound by the switch would not take the values assigned to it.
	if assignsTo(pass, s.Body, pass.TypesInfo.Uses[value]) {
		return
	}

	for _, clause := range s.Body.List {
		if assertsAgain(pass, clause.(*ast.CaseClause), pass.TypesInfo.Uses[value]) {
			pass.Reportf(guard.Pos(), "assigning the result of this type assertion to a variable (switch %[1]s := %[1]s.(type)) "+
				"could eliminate type assertions in switch cases", value.Name)

			return
		}
	}
}

// assertsAgain reports whether a clause of one type asserts value to it, and
// asserts nothing else.
func assertsAgain(pass *analysis.Pass, clause *ast.CaseClause, value types.Object) bool {
	if len(clause.List) != 1 {
		return false
	}

	again, other := false, false

	for _, stmt := range clause.Body {
		ast.Inspect(stmt, func(n ast.Node) bool {
			assert, ok := n.(*ast.TypeAssertExpr)
			if !ok || assert.Type == nil {
				return true
			}

			if id, ok := assert.X.(*ast.Ident); !ok || pass.TypesInfo.Uses[id] != value {
				other = true
			} else if types.Identical(pass.TypesInfo.TypeOf(assert.Type), pass.TypesInfo.TypeOf(clause.List[0])) {
				again = true
			}

			return true
		})
	}

	return again && !other
}

// prints maps the functions that print their arguments to the position of the
// first of those.
var prints = func() map[string]int {
	found := map[string]int{"fmt.Fprint": 1, "fmt.Fprintln": 1}

	for _, name := range []string{"Print", "Println", "Sprint"} {
		found["fmt."+name] = 0
	}

	for _, name := range []string{"Print", "Println", "Fatal", "Fatalln", "Panic", "Panicln"} {
		found["log."+name], found["(*log.Logger)."+name] = 0, 0
	}

	for _, name := range []string{"Log", "Error", "Fatal", "Skip"} {
		found["(*testing.common)."+name], found["(testing.TB)."+name] = 0, 0
	}

	return found
}()

func printedSprintf(pass *analysis.Pass, n ast.Node) {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return
	}

	name := typeinfo.CalleeName(pass.TypesInfo, call)

	first, ok := prints[name]
	if !ok || len(call.Args) != first+1 {
		return
	}

	sprintf, ok := call.Args[first].(*ast.CallExpr)
	if !ok || typeinfo.CalleeName(pass.TypesInfo, sprintf) != "fmt.Sprintf" {
		return
	}

	// The formatting sibling of Println is Printf.
	fun := types.ExprString(call.Fun)
	note := ""

	// log's formatting functions add the newline, fmt's do not.
	if name == "fmt.Println" || name == "fmt.Fprintln" {
		note = ", and end the format with a newline"
	}

	pass.Reportf(call.Pos(), "should use %sf(...) instead of %s(fmt.Sprintf(...))%s",
		strings.TrimSuffix(fun, "ln"), fun, note)
}

func loneSprint(pass *analysis.Pass, n ast.Node) {
	call, ok := n.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return
	}

	name := typeinfo.CalleeName(pass.TypesInfo, call)
	if name != "fmt.Sprintf" && name != "fmt.Sprint" {
		return
	}

	text, ok := call.Args[0].(*ast.BasicLit)
	if !ok || text.Kind != token.STRING || name == "fmt.Sprintf" && strings.Contains(text.Value, "%") {
		return
	}

	pass.Reportf(call.Pos(), "unnecessary use of %s", name)
}

func sameAssertion(pass *analysis.Pass, n ast.Node) {
	assert, ok := n.(*ast.TypeAssertExpr)
	if !ok || assert.Type == nil {
		return
	}

	has := pass.TypesInfo.TypeOf(assert.X)
	// With comma-ok the assertion has a second result and tells nil apart.
	if types.Identical(has, pass.TypesInfo.TypeOf(assert.Type)) && types.Identical(has, pass.TypesInfo.TypeOf(assert)) {
		pass.Reportf(assert.Pos(), "type assertion to the same type: %s already has type %s",
			types.ExprString(assert.X), types.TypeString(has, types.RelativeTo(pass.Pkg)))
	}
}
