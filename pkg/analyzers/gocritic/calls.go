package gocritic

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/types/typeutil"

	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
)

func (c checker) call(call *ast.CallExpr) {
	// The checks look at arguments one by one.
	if c.spreads(call) {
		return
	}

	name := typeinfo.CalleeName(c.TypesInfo, call)
	if name == "" {
		c.handlerConversion(call)

		return
	}

	c.argOrder(call, name)
	c.badCall(call, name)
	c.duplicateArgs(call, name)
	c.flagName(call, name)
	c.regexpMust(call, name)
	c.wrapper(call, name)
}

// spreads reports whether one call gives all the arguments of call.
func (c checker) spreads(call *ast.CallExpr) bool {
	if len(call.Args) != 1 {
		return false
	}

	_, many := c.TypesInfo.TypeOf(call.Args[0]).(*types.Tuple)

	return many
}

// argOrder reports a literal searched for a value, which is likely meant the
// other way round.
func (c checker) argOrder(call *ast.CallExpr, name string) {
	pkg, fn, _ := strings.Cut(name, ".")
	if pkg != "strings" && pkg != "bytes" || !oneOf(fn, "HasPrefix HasSuffix Contains TrimPrefix TrimSuffix Split") {
		return
	}

	if c.literal(call.Args[0]) && !c.literal(call.Args[1]) {
		c.report(call.Pos(), "argOrder", "%s and %s arguments order looks reversed", c.text(call.Args[0]), c.text(call.Args[1]))
	}
}

// literal reports whether e is a string literal, or a byte slice made of
// literals.
func (c checker) literal(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.BasicLit:
		return true
	case *ast.CompositeLit:
		for _, elt := range e.Elts {
			if _, ok := elt.(*ast.BasicLit); !ok {
				return false
			}
		}

		return true
	case *ast.CallExpr:
		return c.TypesInfo.Types[e.Fun].IsType() && c.literal(e.Args[0])
	}

	return false
}

func (c checker) badCall(call *ast.CallExpr, name string) {
	switch name {
	case "strings.Replace", "bytes.Replace":
		c.zeroCount(call.Args[3])
	case "strings.SplitN", "bytes.SplitN":
		c.zeroCount(call.Args[2])
	case "append":
		if len(call.Args) == 1 {
			c.report(call.Pos(), "badCall", "no-op append call, probably missing arguments")
		}
	case "path/filepath.Join":
		if len(call.Args) == 1 && !call.Ellipsis.IsValid() {
			c.report(call.Pos(), "badCall", "suspicious Join on 1 argument")
		}
	}
}

func (c checker) zeroCount(n ast.Expr) {
	if c.isConstInt(n, "0") {
		c.report(n.Pos(), "badCall", "suspicious arg 0, probably meant -1")
	}
}

// comparedArgs lists the functions that make no sense with one value twice, by
// the positions of the two arguments.
var comparedArgs = map[string][2]int{
	"copy": {0, 1}, "reflect.DeepEqual": {0, 1}, "maps.Equal": {0, 1},
	"slices.Equal": {0, 1}, "slices.Compare": {0, 1},
	"math.Max": {0, 1}, "math.Min": {0, 1}, "math.Dim": {0, 1},
	"go/types.Identical": {0, 1}, "go/types.IdenticalIgnoreTags": {0, 1},
	"image/draw.Draw": {0, 2}, "strings.Replace": {1, 2}, "strings.ReplaceAll": {1, 2}, "bytes.Replace": {1, 2},
}

func (c checker) duplicateArgs(call *ast.CallExpr, name string) {
	pos, listed := comparedArgs[name]

	pkg, fn, _ := strings.Cut(name, ".")
	switch {
	case pkg == "strings" && oneOf(fn, "Contains HasPrefix HasSuffix Index LastIndex Split SplitN SplitAfter SplitAfterN Compare EqualFold"),
		pkg == "bytes" && oneOf(fn, "Contains HasPrefix HasSuffix Index LastIndex Split SplitN SplitAfter Compare EqualFold Equal"):
		pos, listed = [2]int{0, 1}, true
	}

	if listed && c.pure(call.Args[pos[0]]) && c.same(call.Args[pos[0]], call.Args[pos[1]]) {
		c.report(call.Pos(), "dupArg", "suspicious duplicated args in %s", c.text(call))
		return
	}

	// x.Equal(x) and its like.
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if ok && len(call.Args) == 1 && oneOf(sel.Sel.Name, "Equal Equals Compare Cmp") &&
		c.TypesInfo.Selections[sel] != nil && c.pure(sel.X) && c.same(sel.X, call.Args[0]) {
		c.report(call.Pos(), "dupArg", "suspicious method call with the same argument and receiver")
	}
}

func (c checker) flagName(call *ast.CallExpr, name string) {
	fn, ok := strings.CutPrefix(name, "flag.")
	if !ok {
		return
	}

	kind, isVar := strings.CutSuffix(fn, "Var")
	if !oneOf(kind, "Bool Duration Float64 Int Int64 String Uint Uint64") {
		return
	}

	arg := call.Args[0]
	if isVar {
		arg = call.Args[1]
	}

	v := c.TypesInfo.Types[arg].Value
	if v == nil || v.Kind() != constant.String {
		return
	}

	flag := constant.StringVal(v)

	switch {
	case flag == "":
		c.report(call.Pos(), "flagName", "empty flag name")
	case strings.HasPrefix(flag, "-"):
		c.report(call.Pos(), "flagName", "flag name %q should not start with a hyphen", flag)
	case strings.Contains(flag, "="):
		c.report(call.Pos(), "flagName", "flag name %q should not contain '='", flag)
	case strings.ContainsAny(flag, " \t\n"):
		c.report(call.Pos(), "flagName", "flag name %q contains whitespace", flag)
	}
}

func (c checker) regexpMust(call *ast.CallExpr, name string) {
	if (name == "regexp.Compile" || name == "regexp.CompilePOSIX") && c.TypesInfo.Types[call.Args[0]].Value != nil {
		c.report(call.Pos(), "regexpMust", "for const patterns like %s, use regexp.Must%s",
			c.text(call.Args[0]), strings.TrimPrefix(name, "regexp."))
	}
}

// declares reports whether the package under analysis declares what call names.
// Its wrappers are written with the calls that they wrap.
func (c checker) declares(call *ast.CallExpr) bool {
	fn := typeutil.Callee(c.TypesInfo, call)

	return fn != nil && fn.Pkg() == c.Pkg
}

// wrapper reports calls that a function of the same package says more plainly.
func (c checker) wrapper(call *ast.CallExpr, name string) {
	if c.declares(call) {
		return
	}

	use := c.wrapperOf(call, name)
	if use != "" {
		c.report(call.Pos(), "wrapperFunc", "use %s method in `%s`", use, c.text(call))
	}
}

func (c checker) wrapperOf(call *ast.CallExpr, name string) string {
	arg := func(i int) string { return c.text(call.Args[i]) }
	pkg, fn, _ := strings.Cut(name, ".")

	switch {
	case name == "(*sync.WaitGroup).Add" && c.isConstInt(call.Args[0], "-1"):
		return "WaitGroup.Done"
	case name == "(*bytes.Buffer).Truncate" && c.isConstInt(call.Args[0], "0"):
		return "Buffer.Reset"
	case (name == "strings.Replace" || name == "bytes.Replace") && c.isConstInt(call.Args[3], "-1"):
		return pkg + ".ReplaceAll"
	case (name == "strings.SplitN" || name == "bytes.SplitN") && c.isConstInt(call.Args[2], "-1"):
		return pkg + ".Split"
	case (pkg == "strings" || pkg == "bytes") && fn == "Map" && oneOf(arg(0), "unicode.ToUpper unicode.ToLower unicode.ToTitle"):
		return pkg + "." + strings.TrimPrefix(arg(0), "unicode.")
	case (pkg == "strings" || pkg == "bytes") && fn == "TrimFunc" && arg(1) == "unicode.IsSpace":
		return pkg + ".TrimSpace"
	case name == "image/draw.DrawMask" && arg(4) == "nil" && arg(5) == "image.Point{}":
		return "draw.Draw"
	}

	return ""
}

// handlerConversion reports http.HandlerFunc(http.NotFound).
func (c checker) handlerConversion(call *ast.CallExpr) {
	to, ok := c.TypesInfo.TypeOf(call.Fun).(*types.Named)
	if !ok || !c.TypesInfo.Types[call.Fun].IsType() || to.String() != "net/http.HandlerFunc" {
		return
	}

	if c.text(call.Args[0]) == "http.NotFound" {
		c.report(call.Pos(), "wrapperFunc", "use http.NotFoundHandler method in `%s`", c.text(call))
	}
}

// containsSuggestion reports an index compared only to learn whether there is a
// match.
func (c checker) containsSuggestion(b *ast.BinaryExpr) {
	found := b.Op == token.GEQ && c.isConstInt(b.Y, "0") || b.Op == token.NEQ && c.isConstInt(b.Y, "-1")

	call, ok := b.X.(*ast.CallExpr)
	if !ok || !found || c.spreads(call) {
		return
	}

	pkg, fn, _ := strings.Cut(typeinfo.CalleeName(c.TypesInfo, call), ".")
	if pkg != "strings" && pkg != "bytes" || !oneOf(fn, "Index IndexAny IndexRune") || c.declares(call) {
		return
	}

	c.report(b.Pos(), "wrapperFunc", "suggestion: %s.Contains%s(%s, %s)",
		pkg, strings.TrimPrefix(fn, "Index"), c.text(call.Args[0]), c.text(call.Args[1]))
}
