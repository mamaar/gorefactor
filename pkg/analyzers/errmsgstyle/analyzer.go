// Package errmsgstyle finds error strings that read badly once another error
// wraps them.
package errmsgstyle

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/mamaar/gorefactor/pkg/analyzers/filedata"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// Analyzer reports the messages of errors.New and fmt.Errorf outside test files.
var Analyzer = &analysis.Analyzer{
	Name:     "errmsgstyle",
	Doc:      `detects error strings that are capitalized, end with punctuation or start with "failed to"`,
	Requires: []*analysis.Analyzer{filedata.Analyzer, suppress.Analyzer},
	Run:      run,
}

const punctuation = ".,:;!?\n"

// checker looks at the error strings of one file.
type checker struct {
	pass     *analysis.Pass
	content  []byte
	declared map[string]bool
}

func run(pass *analysis.Pass) (any, error) {
	content := pass.ResultOf[filedata.Analyzer].(*filedata.Data).Content
	files := slices.DeleteFunc(slices.Clone(pass.Files), func(f *ast.File) bool {
		return strings.HasSuffix(pass.Fset.File(f.FileStart).Name(), "_test.go")
	})
	declared := declaredNames(files)

	for _, file := range files {
		c := checker{pass, content[file], declared}

		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if ok && createsError(pass.TypesInfo, call) {
				c.checkMessage(call.Args[0])
			}

			return true
		})
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// declaredNames returns the functions, methods and types files declare. An
// error string may start with one, whatever its case.
func declaredNames(files []*ast.File) map[string]bool {
	names := make(map[string]bool)

	for _, file := range files {
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				names[decl.Name.Name] = true
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					typeSpec, ok := spec.(*ast.TypeSpec)
					if ok {
						names[typeSpec.Name.Name] = true
					}
				}
			}
		}
	}

	return names
}

func createsError(info *types.Info, call *ast.CallExpr) bool {
	fn := typeutil.StaticCallee(info, call)
	return fn != nil && (fn.FullName() == "errors.New" || fn.FullName() == "fmt.Errorf")
}

func (c checker) checkMessage(message ast.Expr) {
	operands := concatenated(message)

	first, ok := operands[0].(*ast.BasicLit)
	if ok && !suppress.At(c.pass, first.Pos()) {
		c.checkStart(first, slices.ContainsFunc(operands, wraps))
	}

	last, ok := operands[len(operands)-1].(*ast.BasicLit)
	if ok && !suppress.At(c.pass, last.Pos()) {
		c.checkEnd(last)
	}
}

// concatenated returns the operands of a string concatenation in order.
func concatenated(e ast.Expr) []ast.Expr {
	e = ast.Unparen(e)

	sum, ok := e.(*ast.BinaryExpr)
	if !ok {
		return []ast.Expr{e}
	}

	return append(concatenated(sum.X), concatenated(sum.Y)...)
}

func wraps(e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	return ok && strings.Contains(lit.Value, "%w")
}

// checkStart reports a capital letter and a "failed to" at the start of lit. The
// prefix can go only if the message wraps the cause: without one it is all that
// says something went wrong.
func (c checker) checkStart(lit *ast.BasicLit, wraps bool) {
	value := c.value(lit)

	rest, ok := strings.CutPrefix(value, "failed to ")
	if !ok {
		rest, ok = strings.CutPrefix(value, "Failed to ")
	}

	if ok {
		if wraps && !strings.HasPrefix(rest, "%w") {
			c.report(lit, `error string starts with "failed to": drop the prefix`, c.replaceStart(lit, value, rest))
			return
		}

		c.report(lit, `error string starts with "failed to": say what went wrong instead`, nil)
	}

	if c.capitalized(value) {
		c.report(lit, "error string is capitalized: start with a lower-case letter", c.replaceStart(lit, value, value))
	}
}

// checkEnd reports punctuation at the end of lit.
func (c checker) checkEnd(lit *ast.BasicLit) {
	value := c.value(lit)
	if value == "" || !strings.ContainsRune(punctuation, rune(value[len(value)-1])) {
		return
	}

	c.report(lit, "error string ends with punctuation or a newline: drop it", c.dropEnd(lit, value))
}

func (c checker) report(lit *ast.BasicLit, message string, edits []analysis.TextEdit) {
	d := analysis.Diagnostic{Pos: lit.Pos(), End: lit.End(), Message: message}
	if edits != nil {
		d.SuggestedFixes = []analysis.SuggestedFix{{Message: "Rewrite the error string", TextEdits: edits}}
	}

	c.pass.Report(d)
}

// capitalized reports whether s starts with a capital letter that is not part of
// a name: an initialism, a qualified or mixed-case name, a call or a declaration
// of the package.
func (c checker) capitalized(s string) bool {
	word, _, _ := strings.Cut(s, " ")
	word = strings.TrimRightFunc(word, unicode.IsPunct)

	first, size := utf8.DecodeRuneInString(word)
	if !unicode.IsUpper(first) || c.declared[word] {
		return false
	}

	return !strings.ContainsFunc(word[size:], func(r rune) bool {
		return unicode.IsUpper(r) || unicode.IsDigit(r) || strings.ContainsRune("(._", r)
	})
}

// replaceStart makes lit, with the given value, start with rest, in lower case
// unless that is a name. It returns nil if the source spells the start with
// escapes.
func (c checker) replaceStart(lit *ast.BasicLit, value, rest string) []analysis.TextEdit {
	old, replacement := value[:len(value)-len(rest)], ""

	if c.capitalized(rest) {
		first, size := utf8.DecodeRuneInString(rest)
		old += rest[:size]
		replacement = string(unicode.ToLower(first))
	}

	if !strings.HasPrefix(c.source(lit)[1:], old) {
		return nil
	}

	start := lit.Pos() + 1

	return []analysis.TextEdit{{Pos: start, End: start + token.Pos(len(old)), NewText: []byte(replacement)}}
}

// dropEnd removes the punctuation at the end of lit, with the given value. It
// returns nil if the source spells it with other escapes than \n or if nothing
// would be left.
func (c checker) dropEnd(lit *ast.BasicLit, value string) []analysis.TextEdit {
	source := c.source(lit)
	source = source[:len(source)-1]
	end := lit.Pos() + token.Pos(len(source))

	for strings.TrimRight(value, punctuation) != value {
		last := value[len(value)-1:]
		value = value[:len(value)-1]

		trimmed, ok := strings.CutSuffix(source, last)
		if !ok && last == "\n" {
			trimmed, ok = strings.CutSuffix(source, `\n`)
		}

		if !ok {
			return nil
		}

		source = trimmed
	}

	if value == "" {
		return nil
	}

	return []analysis.TextEdit{{Pos: lit.Pos() + token.Pos(len(source)), End: end}}
}

func (c checker) source(lit *ast.BasicLit) string {
	file := c.pass.Fset.File(lit.Pos())
	return string(c.content[file.Offset(lit.Pos()):file.Offset(lit.End())])
}

func (c checker) value(lit *ast.BasicLit) string {
	return constant.StringVal(c.pass.TypesInfo.Types[lit].Value)
}
