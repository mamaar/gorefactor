package errorwrap

import (
	"go/ast"
	"go/types"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/mamaar/gorefactor/pkg/analyzers/stmtfacts"
)

// contextText turns a function name into the words an error is wrapped with,
// keeping initialisms: "parseOLSurface" gives "parse OL surface". A name of one
// word says little alone, so its receiver type or package comes first, unless
// they are the same word.
func contextText(qualifier, name string) string {
	words := splitWords(name)
	if len(words) == 1 && !strings.EqualFold(qualifier, name) {
		words = append(splitWords(qualifier), words...)
	}

	return strings.Join(words, " ")
}

func splitWords(name string) []string {
	var words []string

	for part := range strings.SplitSeq(name, "_") {
		runes := []rune(part)
		start := 0

		for i := 1; i < len(runes); i++ {
			if startsWord(runes, i) {
				words = append(words, lowerWord(string(runes[start:i])))
				start = i
			}
		}

		if len(runes) > 0 {
			words = append(words, lowerWord(string(runes[start:])))
		}
	}

	return words
}

// startsWord reports whether a new word starts at runes[i]: an upper case
// letter after another kind, or the last one of a run of them that a lower case
// letter follows, unless that is the plural s of an initialism (IDs).
func startsWord(runes []rune, i int) bool {
	if !unicode.IsUpper(runes[i]) {
		return false
	}

	if !unicode.IsUpper(runes[i-1]) {
		return true
	}

	rest := runes[i+1:]
	if len(rest) == 0 || !unicode.IsLower(rest[0]) {
		return false
	}

	return rest[0] != 's' || len(rest) > 1 && !unicode.IsUpper(rest[1])
}

// lowerWord lowers word unless it is an initialism.
func lowerWord(word string) string {
	upper := 0

	for _, r := range word {
		if unicode.IsUpper(r) {
			upper++
		}
	}

	if upper > 1 {
		return word
	}

	return strings.ToLower(word)
}

// declContext returns the context text for errors returned by fn.
func declContext(pkg *types.Package, fn *ast.FuncDecl) string {
	receiver, _, isMethod := strings.Cut(qualifiedName(fn), ".")
	if !isMethod {
		receiver = packageQualifier(pkg)
	}

	return contextText(receiver, fn.Name.Name)
}

// funcContext is declContext for a function known by its type information.
func funcContext(fn *types.Func) string {
	recv := fn.Signature().Recv()
	if recv == nil {
		return contextText(packageQualifier(fn.Pkg()), fn.Name())
	}

	t := recv.Type()

	ptr, ok := t.(*types.Pointer)
	if ok {
		t = ptr.Elem()
	}

	named, ok := t.(*types.Named)
	if !ok {
		return contextText("", fn.Name())
	}

	return contextText(named.Obj().Name(), fn.Name())
}

func packageQualifier(pkg *types.Package) string {
	if pkg == nil || pkg.Name() == "main" {
		return ""
	}

	return pkg.Name()
}

// ContextFromCallers returns the full names of the functions whose error some
// caller in files already wraps with the context the fixer would add inside
// the function.
func ContextFromCallers(info *types.Info, files []*ast.File) []string {
	var names []string

	for cur := range inspector.New(files).Root().Preorder((*ast.ReturnStmt)(nil)) {
		ret := cur.Node().(*ast.ReturnStmt)
		for _, expr := range ret.Results {
			format, wrapped := wrapCall(expr)
			if wrapped == nil {
				continue
			}

			var stack []ast.Node
			for c := range cur.Enclosing() {
				stack = append(stack, c.Node())
			}

			slices.Reverse(stack)

			callee := staticCallee(info, originCall(stack, wrapped.Name))
			if callee != nil && hasSegment(format, funcContext(callee)) {
				names = append(names, callee.FullName())
			}
		}
	}

	return names
}

// wrapCall returns the format and the last argument of a fmt.Errorf call that
// wraps a variable, or a nil variable for any other expression.
func wrapCall(expr ast.Expr) (format string, wrapped *ast.Ident) {
	call, ok := expr.(*ast.CallExpr)
	if !ok || types.ExprString(call.Fun) != "fmt.Errorf" || len(call.Args) < 2 {
		return "", nil
	}

	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok {
		return "", nil
	}

	format, err := strconv.Unquote(lit.Value)
	if err != nil || !strings.HasSuffix(format, "%w") {
		return "", nil
	}

	wrapped, _ = call.Args[len(call.Args)-1].(*ast.Ident)

	return format, wrapped
}

// hasSegment reports whether one of the colon-separated parts of format is context.
func hasSegment(format, context string) bool {
	return slices.ContainsFunc(strings.Split(format, ": "), func(segment string) bool {
		return strings.EqualFold(segment, context)
	})
}

// staticCallee returns the declared function call calls, or nil when call is
// nil or dynamic, or the package is not type-checked.
func staticCallee(info *types.Info, call *ast.CallExpr) *types.Func {
	if call == nil || info.Uses == nil {
		return nil
	}

	fn := typeutil.StaticCallee(info, call)
	if fn == nil {
		return nil
	}

	return fn.Origin()
}

// originCall returns the call whose result the variable name holds at the
// innermost node of stack, judged by the statements before it on the way out to
// the function; nil when that is something else or unclear.
func originCall(stack []ast.Node, name string) *ast.CallExpr {
	for i := len(stack) - 1; i > 0; i-- {
		_, isLiteral := stack[i-1].(*ast.FuncLit)
		if isLiteral {
			return nil
		}

		for _, stmt := range slices.Backward(stmtsBefore(stack[i-1], stack[i])) {
			assign, ok := stmt.(*ast.AssignStmt)
			if ok && assignedIndex(assign, name) >= 0 {
				return assignedCall(assign, name)
			}

			if stmtfacts.AssignsBefore(stmt, name, stmt.End()) {
				return nil
			}
		}
	}

	return nil
}

// stmtsBefore returns the statements parent runs before its child.
func stmtsBefore(parent, child ast.Node) []ast.Stmt {
	var list []ast.Stmt

	switch p := parent.(type) {
	case *ast.BlockStmt:
		list = p.List
	case *ast.CaseClause:
		list = p.Body
	case *ast.CommClause:
		list = p.Body
	case *ast.IfStmt:
		if p.Init != nil && p.Init != child {
			return []ast.Stmt{p.Init}
		}
	}

	i := slices.IndexFunc(list, func(s ast.Stmt) bool { return s == child })

	return list[:max(i, 0)]
}

// assignedIndex returns the position of name on the left of assign, or -1.
func assignedIndex(assign *ast.AssignStmt, name string) int {
	return slices.IndexFunc(assign.Lhs, func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == name
	})
}

// assignedCall returns the call that gives name its value in assign, if any.
func assignedCall(assign *ast.AssignStmt, name string) *ast.CallExpr {
	value := assign.Rhs[0]
	if len(assign.Rhs) > 1 {
		value = assign.Rhs[assignedIndex(assign, name)]
	}

	call, _ := ast.Unparen(value).(*ast.CallExpr)

	return call
}
