package staticcheck

import (
	"go/ast"
	"go/build/constraint"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// The SA checks of expressions and conditions whose outcome is known.
var (
	SA4001 = newCheck("SA4001", "&*x and *&x", addressOfDeref)
	SA4003 = newCheck("SA4003", "comparisons that a type's range decides", outOfRange)
	SA4012 = newCheck("SA4012", "comparisons with NaN", comparedWithNaN)
	SA4013 = newCheck("SA4013", "booleans negated twice", doubleNegation)
	SA4014 = newCheck("SA4014", "conditions repeated in an if/else chain", repeatedConditions)
	SA4015 = callCheck("SA4015", "rounding of converted integers", roundedInteger)
	SA4016 = newCheck("SA4016", "bitwise operations with zero", bitwiseWithZero)
	SA4022 = newCheck("SA4022", "addresses compared with nil", addressAgainstNil)
	SA4024 = newCheck("SA4024", "lengths compared with what they cannot be", negativeLength)
	SA4025 = newCheck("SA4025", "integer divisions of literals that give zero", zeroDivision)
	SA4026 = newCheck("SA4026", "negative zero written as a constant", negativeZero)
	SA4028 = newCheck("SA4028", "remainders of dividing by one", remainderOfOne)
	SA4032 = newCheck("SA4032", "targets that the file is not built for", impossibleTarget)
)

func addressOfDeref(pass *analysis.Pass, n ast.Node) {
	switch n := n.(type) {
	case *ast.UnaryExpr:
		if _, ok := ast.Unparen(n.X).(*ast.StarExpr); ok && n.Op == token.AND {
			pass.Reportf(n.Pos(), "&*x will be simplified to x. It will not copy x.")
		}
	case *ast.StarExpr:
		if u, ok := ast.Unparen(n.X).(*ast.UnaryExpr); ok && u.Op == token.AND {
			pass.Reportf(n.Pos(), "*&x will be simplified to x. It will not copy x.")
		}
	}
}

// mirrored returns the comparison that holds with the operands swapped.
func mirrored(op token.Token) token.Token {
	switch op {
	case token.LSS:
		return token.GTR
	case token.GTR:
		return token.LSS
	case token.LEQ:
		return token.GEQ
	case token.GEQ:
		return token.LEQ
	}

	return op
}

// againstConstant returns b as "x op bound", with bound its constant side.
func againstConstant(pass *analysis.Pass, b *ast.BinaryExpr) (x ast.Expr, op token.Token, bound ast.Expr) {
	switch b.Op {
	case token.EQL, token.NEQ, token.LSS, token.GTR, token.LEQ, token.GEQ:
	default:
		return nil, 0, nil
	}

	left, right := pass.TypesInfo.Types[b.X].Value, pass.TypesInfo.Types[b.Y].Value

	switch {
	case left == nil && right != nil:
		return b.X, b.Op, b.Y
	case right == nil && left != nil:
		return b.Y, mirrored(b.Op), b.X
	}

	return nil, 0, nil
}

// extreme returns the smallest or largest value of the integer type kind, if
// name is the constant of package math for it.
func extreme(name string, kind types.BasicKind) (value constant.Value, smallest bool) {
	sizes := map[types.BasicKind]struct {
		name     string
		bits     uint
		unsigned bool
	}{
		types.Int8: {"Int8", 8, false}, types.Int16: {"Int16", 16, false},
		types.Int32: {"Int32", 32, false}, types.Int64: {"Int64", 64, false},
		types.Uint8: {"Uint8", 8, true}, types.Uint16: {"Uint16", 16, true},
		types.Uint32: {"Uint32", 32, true}, types.Uint64: {"Uint64", 64, true},
	}

	size, ok := sizes[kind]
	if !ok {
		return nil, false
	}

	one := constant.MakeInt64(1)

	if size.unsigned {
		if name == "math.Max"+size.name {
			return constant.BinaryOp(constant.Shift(one, token.SHL, size.bits), token.SUB, one), false
		}

		return nil, false
	}

	half := constant.Shift(one, token.SHL, size.bits-1)

	switch name {
	case "math.Max" + size.name:
		return constant.BinaryOp(half, token.SUB, one), false
	case "math.Min" + size.name:
		return constant.UnaryOp(token.SUB, half, 0), true
	}

	return nil, false
}

// literalExtreme returns the constant of package math, or 0, if v written as a
// number is an end of the range of the type.
func literalExtreme(v constant.Value, basic *types.Basic) (name string, value constant.Value, smallest bool) {
	v = constant.ToInt(v)
	if basic.Info()&types.IsUnsigned != 0 && constant.Sign(v) == 0 {
		return "0", v, true
	}

	for _, size := range []string{"Int8", "Int16", "Int32", "Int64", "Uint8", "Uint16", "Uint32", "Uint64"} {
		name = "math.Max" + size
		if largest, _ := extreme(name, basic.Kind()); largest != nil && constant.Compare(largest, token.EQL, v) {
			return name, largest, false
		}
	}

	return "", nil, false
}

func outOfRange(pass *analysis.Pass, n ast.Node) {
	b, ok := n.(*ast.BinaryExpr)
	if !ok {
		return
	}

	x, op, bound := againstConstant(pass, b)
	if x == nil {
		return
	}

	t := pass.TypesInfo.TypeOf(x)

	basic, ok := t.Underlying().(*types.Basic)
	if !ok || basic.Info()&types.IsInteger == 0 {
		return
	}

	name := qualified(pass, bound)
	value, smallest := extreme(name, basic.Kind())

	if _, ok := ast.Unparen(bound).(*ast.BasicLit); ok {
		name, value, smallest = literalExtreme(pass.TypesInfo.Types[bound].Value, basic)
	}

	if value == nil || !constant.Compare(value, token.EQL, constant.ToInt(pass.TypesInfo.Types[bound].Value)) {
		return
	}

	typ := types.TypeString(t, types.RelativeTo(pass.Pkg))

	switch {
	case smallest && op == token.LSS:
		pass.Reportf(b.Pos(), "no value of type %s is less than %s", typ, name)
	case smallest && op == token.GEQ:
		pass.Reportf(b.Pos(), "every value of type %s is >= %s", typ, name)
	case !smallest && op == token.GTR:
		pass.Reportf(b.Pos(), "no value of type %s is greater than %s", typ, name)
	case !smallest && op == token.LEQ:
		pass.Reportf(b.Pos(), "every value of type %s is <= %s", typ, name)
	}
}

func comparedWithNaN(pass *analysis.Pass, n ast.Node) {
	b, ok := n.(*ast.BinaryExpr)
	if !ok || !b.Op.IsOperator() || b.Op.Precedence() != token.EQL.Precedence() {
		return
	}

	for _, side := range []ast.Expr{b.X, b.Y} {
		if call, ok := ast.Unparen(side).(*ast.CallExpr); ok && callee(pass, call) == "math.NaN" {
			pass.Reportf(b.Pos(), "no value is equal to NaN, not even NaN itself")

			return
		}
	}
}

func doubleNegation(pass *analysis.Pass, n ast.Node) {
	outer, ok := n.(*ast.UnaryExpr)
	if !ok || outer.Op != token.NOT {
		return
	}

	if inner, ok := ast.Unparen(outer.X).(*ast.UnaryExpr); ok && inner.Op == token.NOT {
		pass.Reportf(outer.Pos(), "negating a boolean twice has no effect; is this a typo?")
	}
}

// chain returns the conditions of the if/else if statements that start at
// stmt, if evaluating them changes nothing that a later one could see.
func chain(stmt *ast.IfStmt) []ast.Expr {
	var conditions []ast.Expr

	for stmt != nil {
		if stmt.Init != nil || !inert(stmt.Cond) {
			return nil
		}

		conditions = append(conditions, stmt.Cond)
		stmt, _ = stmt.Else.(*ast.IfStmt)
	}

	return conditions
}

func repeatedConditions(pass *analysis.Pass, n ast.Node) {
	file, ok := n.(*ast.File)
	if !ok {
		return
	}

	continued := make(map[*ast.IfStmt]bool)

	ast.Inspect(file, func(n ast.Node) bool {
		stmt, ok := n.(*ast.IfStmt)
		if !ok {
			return true
		}

		if next, ok := stmt.Else.(*ast.IfStmt); ok {
			continued[next] = true
		}

		if continued[stmt] {
			return true
		}

		seen := make(map[string]bool)

		for _, cond := range chain(stmt) {
			source := types.ExprString(cond)
			if seen[source] {
				pass.Reportf(cond.Pos(), "this condition occurs multiple times in this if/else if chain")
			}

			seen[source] = true
		}

		return true
	})
}

func roundedInteger(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	switch fn {
	case "math.Ceil", "math.Floor", "math.Trunc", "math.IsNaN", "math.IsInf":
	default:
		return
	}

	conversion, ok := ast.Unparen(call.Args[0]).(*ast.CallExpr)
	if !ok || len(conversion.Args) != 1 || !pass.TypesInfo.Types[conversion.Fun].IsType() {
		return
	}

	arg := pass.TypesInfo.Types[conversion.Args[0]]
	if basic, ok := arg.Type.Underlying().(*types.Basic); ok && arg.Value == nil && basic.Info()&types.IsInteger != 0 {
		pass.Reportf(call.Pos(), "calling %s on a converted integer is pointless", fn)
	}
}

// isZeroOperand reports whether e is written as 0 or is a constant of this
// package that iota made 0. Other constants that are 0 may be meant to be set.
func isZeroOperand(pass *analysis.Pass, e ast.Expr) bool {
	if n, ok := intConstant(pass, e); !ok || n != 0 {
		return false
	}

	if _, ok := ast.Unparen(e).(*ast.BasicLit); ok {
		return true
	}

	id, ok := ast.Unparen(e).(*ast.Ident)

	return ok && fromIota(pass, pass.TypesInfo.Uses[id])
}

// fromIota reports whether the declaration of c counts with iota.
func fromIota(pass *analysis.Pass, c types.Object) bool {
	found := false

	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			decl, ok := n.(*ast.GenDecl)
			if !ok || decl.Tok != token.CONST {
				return true
			}

			// A specification without values repeats those before it.
			var values []ast.Expr

			for _, spec := range decl.Specs {
				value := spec.(*ast.ValueSpec)
				if len(value.Values) > 0 {
					values = value.Values
				}

				for i, name := range value.Names {
					if pass.TypesInfo.Defs[name] == c && i < len(values) {
						found = mentions(pass, values[i], types.Universe.Lookup("iota"))
					}
				}
			}

			return false
		})
	}

	return found
}

func bitwiseWithZero(pass *analysis.Pass, n ast.Node) {
	b, ok := n.(*ast.BinaryExpr)
	if !ok || b.Op != token.AND && b.Op != token.OR && b.Op != token.XOR ||
		pass.TypesInfo.Types[b.X].Value != nil || !isZeroOperand(pass, b.Y) {
		return
	}

	left := types.ExprString(b.X)

	result := left
	if b.Op == token.AND {
		result = "0"
	}

	pass.Reportf(b.Pos(), "%s %s %s always equals %s", left, b.Op, types.ExprString(b.Y), result)
}

func isNil(pass *analysis.Pass, e ast.Expr) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)

	return ok && pass.TypesInfo.Uses[id] == types.Universe.Lookup("nil")
}

func isAddress(e ast.Expr) bool {
	u, ok := ast.Unparen(e).(*ast.UnaryExpr)

	return ok && u.Op == token.AND
}

func addressAgainstNil(pass *analysis.Pass, n ast.Node) {
	b, ok := n.(*ast.BinaryExpr)
	if ok && (b.Op == token.EQL || b.Op == token.NEQ) &&
		(isAddress(b.X) && isNil(pass, b.Y) || isAddress(b.Y) && isNil(pass, b.X)) {
		pass.Reportf(b.Pos(), "the address of a variable cannot be nil")
	}
}

func negativeLength(pass *analysis.Pass, n ast.Node) {
	b, ok := n.(*ast.BinaryExpr)
	if !ok {
		return
	}

	x, op, bound := againstConstant(pass, b)

	call, ok := x.(*ast.CallExpr)
	if !ok {
		return
	}

	name := "cap"
	if isBuiltin(pass, call, "len") {
		name = "len"
	} else if !isBuiltin(pass, call, name) {
		return
	}

	limit, ok := intConstant(pass, bound)
	// gocritic's sloppyLen has len against 0.
	if !ok || name == "len" && limit == 0 {
		return
	}

	if op == token.LSS && limit <= 0 || (op == token.LEQ || op == token.EQL) && limit < 0 {
		pass.Reportf(b.Pos(), "builtin function %s does not return negative values", name)
	}
}

func zeroDivision(pass *analysis.Pass, n ast.Node) {
	b, ok := n.(*ast.BinaryExpr)
	if !ok || b.Op != token.QUO {
		return
	}

	x, ok := b.X.(*ast.BasicLit)
	y, also := b.Y.(*ast.BasicLit)

	if !ok || !also || x.Kind != token.INT || y.Kind != token.INT {
		return
	}

	dividend := constant.MakeFromLiteral(x.Value, x.Kind, 0)
	if constant.Sign(dividend) != 0 && constant.Compare(dividend, token.LSS, constant.MakeFromLiteral(y.Value, y.Kind, 0)) {
		pass.Reportf(b.Pos(), "the integer division '%s / %s' results in zero", x.Value, y.Value)
	}
}

func isFloat(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)

	return ok && basic.Info()&types.IsFloat != 0
}

// negativeZero reports -0.0 and the negated conversion of 0 to a float. Other
// spellings, such as -0 in a table of values, are left alone.
func negativeZero(pass *analysis.Pass, n ast.Node) {
	u, ok := n.(*ast.UnaryExpr)
	if !ok || u.Op != token.SUB || !isFloat(pass.TypesInfo.TypeOf(u)) {
		return
	}

	operand, converted := ast.Unparen(u.X), false
	if c, ok := operand.(*ast.CallExpr); ok && len(c.Args) == 1 && pass.TypesInfo.Types[c.Fun].IsType() {
		operand, converted = ast.Unparen(c.Args[0]), true
	}

	lit, ok := operand.(*ast.BasicLit)
	if ok && (lit.Value == "0.0" || lit.Value == "0." || converted && lit.Value == "0") {
		pass.Reportf(u.Pos(), "in Go, constants cannot express negative zero; use math.Copysign(0, -1)")
	}
}

func remainderOfOne(pass *analysis.Pass, n ast.Node) {
	b, ok := n.(*ast.BinaryExpr)
	if !ok || b.Op != token.REM || pass.TypesInfo.Types[b.X].Value != nil {
		return
	}

	// A named 1 is a size that happens to be 1.
	if y, ok := ast.Unparen(b.Y).(*ast.BasicLit); ok && y.Value == "1" {
		pass.Reportf(b.Pos(), "x %% 1 is always zero")
	}
}

var (
	knownOS = strings.Fields("aix android darwin dragonfly freebsd illumos ios js linux netbsd openbsd plan9 solaris wasip1 windows")
	// unixOS holds those for which the unix tag is set.
	unixOS    = strings.Fields("aix android darwin dragonfly freebsd illumos ios linux netbsd openbsd solaris")
	knownArch = strings.Fields("386 amd64 arm arm64 loong64 mips mips64 mips64le mipsle ppc64 ppc64le riscv64 s390x wasm")
	// implied holds the tag that an operating system sets besides its own.
	implied = map[string]string{"android": "linux", "ios": "darwin", "illumos": "solaris"}
)

// fileConstraint returns what a file's name and its build line ask of a target.
func fileConstraint(pass *analysis.Pass, file *ast.File) constraint.Expr {
	var exprs []constraint.Expr

	for _, group := range file.Comments {
		if group.Pos() >= file.Package {
			break
		}

		for _, c := range group.List {
			if expr, err := constraint.Parse(c.Text); err == nil && constraint.IsGoBuild(c.Text) {
				exprs = append(exprs, expr)
			}
		}
	}

	name := strings.TrimSuffix(filepath.Base(pass.Fset.PositionFor(file.Package, false).Filename), ".go")
	parts := strings.Split(strings.TrimSuffix(name, "_test"), "_")

	// The first part is the file's own name, even if a target has the same.
	last := len(parts) - 1
	if last > 0 && slices.Contains(knownArch, parts[last]) {
		exprs = append(exprs, &constraint.TagExpr{Tag: parts[last]})
		last--
	}

	if last > 0 && slices.Contains(knownOS, parts[last]) {
		exprs = append(exprs, &constraint.TagExpr{Tag: parts[last]})
	}

	if len(exprs) == 0 {
		return nil
	}

	all := exprs[0]
	for _, expr := range exprs[1:] {
		all = &constraint.AndExpr{X: all, Y: expr}
	}

	return all
}

// freeTags returns the tags of e that no target decides.
func freeTags(e constraint.Expr, tags []string) []string {
	switch e := e.(type) {
	case *constraint.TagExpr:
		if e.Tag != "unix" && !slices.Contains(knownOS, e.Tag) && !slices.Contains(knownArch, e.Tag) && !slices.Contains(tags, e.Tag) {
			return append(tags, e.Tag)
		}
	case *constraint.NotExpr:
		return freeTags(e.X, tags)
	case *constraint.AndExpr:
		return freeTags(e.Y, freeTags(e.X, tags))
	case *constraint.OrExpr:
		return freeTags(e.Y, freeTags(e.X, tags))
	}

	return tags
}

// buildable reports whether some target out of systems and archs satisfies e.
func buildable(e constraint.Expr, systems, archs []string) bool {
	// Past this many tags of its own, a file is taken to be built anywhere.
	const maxFree = 10

	free := freeTags(e, nil)
	if len(free) > maxFree {
		return true
	}

	for _, system := range systems {
		for _, arch := range archs {
			for set := range 1 << len(free) {
				if e.Eval(func(tag string) bool {
					if i := slices.Index(free, tag); i >= 0 {
						return set&(1<<i) != 0
					}

					return tag == system || tag == arch || tag == implied[system] ||
						tag == "unix" && slices.Contains(unixOS, system)
				}) {
					return true
				}
			}
		}
	}

	return false
}

func impossibleTarget(pass *analysis.Pass, n ast.Node) {
	file, ok := n.(*ast.File)
	if !ok {
		return
	}

	expr := fileConstraint(pass, file)
	if expr == nil {
		return
	}

	ast.Inspect(file, func(n ast.Node) bool {
		b, ok := n.(*ast.BinaryExpr)
		if !ok {
			return true
		}

		if b.Op != token.EQL && b.Op != token.NEQ {
			return true
		}

		// runtime.GOOS is a constant too.
		variable, bound := qualified(pass, b.X), b.Y
		if !strings.HasPrefix(variable, "runtime.GO") {
			variable, bound = qualified(pass, b.Y), b.X
		}

		value, ok := stringConstant(pass, bound)
		if !ok {
			return true
		}

		var possible bool

		switch {
		case variable == "runtime.GOOS" && slices.Contains(knownOS, value):
			possible = buildable(expr, []string{value}, knownArch)
		case variable == "runtime.GOARCH" && slices.Contains(knownArch, value):
			possible = buildable(expr, knownOS, []string{value})
		default:
			return true
		}

		if !possible {
			pass.Reportf(b.Pos(), "this code is only built for targets where %s is never %q", variable, value)
		}

		return true
	})
}
