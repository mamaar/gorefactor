// Package mirror finds conversions between string and []byte that another
// function avoids.
package mirror

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

// Analyzer reports calls with a converted argument where the standard library
// has a function that takes the argument as it is.
var Analyzer = &analysis.Analyzer{
	Name: "mirror",
	Doc:  "detects conversions a mirror function avoids",
	Run:  run,
}

// alternative is the function to call in place of one.
type alternative struct {
	name string
	args []int // the arguments that all have to be conversions
}

var alternatives = table()

// fromRune maps the WriteString methods to what takes the rune of string(r).
var fromRune = map[string]string{
	"(*bufio.Writer).WriteString":    "(*bufio.Writer).WriteRune",
	"(*bytes.Buffer).WriteString":    "(*bytes.Buffer).WriteRune",
	"(*strings.Builder).WriteString": "(*strings.Builder).WriteRune",
}

// table lists every pair of mirrors in both directions.
func table() map[string]alternative {
	t := make(map[string]alternative)

	pair := func(a, b string, args ...int) {
		t[a] = alternative{b, args}
		t[b] = alternative{a, args}
	}

	for _, recv := range []string{
		"*bufio.Writer", "*bytes.Buffer", "*net/http/httptest.ResponseRecorder",
		"*hash/maphash.Hash", "*os.File", "*strings.Builder",
	} {
		pair("("+recv+").Write", "("+recv+").WriteString", 0)
	}

	for _, name := range []string{"Compare", "Contains", "Count", "EqualFold", "HasPrefix", "HasSuffix", "Index", "LastIndex"} {
		pair("bytes."+name, "strings."+name, 0, 1)
	}

	for _, name := range []string{
		"ContainsAny", "ContainsRune", "IndexAny", "IndexByte", "IndexFunc", "IndexRune",
		"LastIndexAny", "LastIndexByte", "LastIndexFunc",
	} {
		pair("bytes."+name, "strings."+name, 0)
	}

	for _, name := range []string{"Match", "FindIndex", "FindSubmatchIndex", "FindAllIndex", "FindAllSubmatchIndex"} {
		full := map[string]string{
			"Match": "MatchString", "FindIndex": "FindStringIndex", "FindSubmatchIndex": "FindStringSubmatchIndex",
			"FindAllIndex": "FindAllStringIndex", "FindAllSubmatchIndex": "FindAllStringSubmatchIndex",
		}[name]
		pair("(*regexp.Regexp)."+name, "(*regexp.Regexp)."+full, 0)
	}

	for _, name := range []string{"DecodeRune", "DecodeLastRune", "FullRune", "RuneCount"} {
		pair("unicode/utf8."+name, "unicode/utf8."+name+"InString", 0)
	}

	pair("unicode/utf8.Valid", "unicode/utf8.ValidString", 0)
	pair("bytes.NewBuffer", "bytes.NewBufferString", 0)
	pair("regexp.Match", "regexp.MatchString", 1)
	pair("hash/maphash.Bytes", "hash/maphash.String", 1)

	return t
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				check(pass, call)
			}

			return true
		})
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

func check(pass *analysis.Pass, call *ast.CallExpr) {
	info := pass.TypesInfo

	fn, ok := typeutil.Callee(info, call).(*types.Func)
	if !ok {
		return
	}

	alt, ok := alternatives[fn.FullName()]
	if !ok || !calledOnOwnType(info, call) {
		return
	}

	if name, ok := fromRune[fn.FullName()]; ok && converts(info, call.Args[0], types.Typ[types.Int32]) {
		report(pass, call, name)

		return
	}

	params := fn.Signature().Params()

	for _, i := range alt.args {
		from := types.Type(types.Typ[types.String])
		if types.Identical(params.At(i).Type(), from) {
			from = types.NewSlice(types.Typ[types.Byte])
		}

		if !converts(info, call.Args[i], from) {
			return
		}
	}

	report(pass, call, alt.name)
}

func report(pass *analysis.Pass, call *ast.CallExpr, name string) {
	pass.Reportf(call.Pos(), "avoid the conversion: use %s", trimPath(name))
}

// trimPath shortens the import path in a function's full name to its last element.
func trimPath(name string) string {
	for full, short := range map[string]string{
		"net/http/httptest.": "httptest.", "hash/maphash.": "maphash.", "unicode/utf8.": "utf8.",
	} {
		name = strings.Replace(name, full, short, 1)
	}

	return name
}

// calledOnOwnType reports whether a method is called on a value of its own
// type. The mirror of a promoted method may be shadowed or missing.
func calledOnOwnType(info *types.Info, call *ast.CallExpr) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return true
	}

	selection := info.Selections[sel]

	return selection == nil || (selection.Kind() == types.MethodVal && len(selection.Index()) == 1)
}

// converts reports whether arg is a conversion of a value of type from to
// string or []byte, or to from a rune.
func converts(info *types.Info, arg ast.Expr, from types.Type) bool {
	conv, ok := ast.Unparen(arg).(*ast.CallExpr)
	if !ok || !info.Types[conv.Fun].IsType() {
		return false
	}

	to := types.Unalias(info.TypeOf(conv.Fun))
	if !types.Identical(to, types.Typ[types.String]) && !types.Identical(to, types.NewSlice(types.Typ[types.Byte])) {
		return false
	}

	return types.Identical(types.Default(info.TypeOf(conv.Args[0])), from)
}
