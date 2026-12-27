package staticcheck

import (
	"go/ast"
	"go/constant"
	"go/token"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
)

// The ST checks, which are about style.
var (
	ST1005 = &analysis.Analyzer{Name: "ST1005", Doc: "badly formed error strings", Run: errorStrings}
	ST1012 = newCheck("ST1012", "error variables without the err prefix", errorNames)
	ST1019 = newCheck("ST1019", "packages imported twice", repeatedImports)
	ST1023 = newCheck("ST1023", "declarations whose type a literal or typed value gives", redundantType(true))
)

// errorStrings reports error strings that would read badly after a colon.
func errorStrings(pass *analysis.Pass) (any, error) {
	// A string may start with the name of a type or function of the package.
	names := make(map[string]bool)

	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				names[n.Name.Name] = true
			case *ast.TypeSpec:
				names[n.Name.Name] = true
			}

			return true
		})
	}

	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			switch n.(type) {
			// The errors that functions of tests make up are read by nobody.
			case *ast.FuncDecl, *ast.FuncLit:
				return !inTest(pass, file.Pos())
			}

			if call, ok := n.(*ast.CallExpr); ok && makesError(pass, call) {
				errorString(pass, call, names)
			}

			return true
		})
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

func makesError(pass *analysis.Pass, call *ast.CallExpr) bool {
	name := typeinfo.CalleeName(pass.TypesInfo, call)

	return name == "errors.New" || name == "fmt.Errorf"
}

func errorString(pass *analysis.Pass, call *ast.CallExpr, names map[string]bool) {
	v := pass.TypesInfo.Types[call.Args[0]].Value
	if v == nil || v.Kind() != constant.String {
		return
	}

	text := constant.StringVal(v)
	if text == "" {
		return
	}

	if strings.ContainsRune(".:!\n", rune(text[len(text)-1])) {
		pass.Reportf(call.Pos(), "error strings should not end with punctuation or newlines")

		return
	}

	word, _, several := strings.Cut(text, " ")
	first, size := utf8.DecodeRuneInString(word)

	// A later capital or digit makes the word a name or an initialism.
	if !several || !unicode.IsUpper(first) || strings.Contains(word, "(") || strings.ContainsFunc(word[size:], func(r rune) bool { return unicode.IsUpper(r) || unicode.IsDigit(r) }) {
		return
	}

	if !names[strings.TrimRightFunc(word, unicode.IsPunct)] {
		pass.Reportf(call.Pos(), "error strings should not be capitalized")
	}
}

func errorNames(pass *analysis.Pass, n ast.Node) {
	file, ok := n.(*ast.File)
	if !ok {
		return
	}

	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}

		for _, spec := range gen.Specs {
			v := spec.(*ast.ValueSpec)
			if len(v.Values) != len(v.Names) {
				continue
			}

			for i, name := range v.Names {
				call, ok := v.Values[i].(*ast.CallExpr)
				if ok && name.Name != "_" && makesError(pass, call) {
					errorName(pass, name)
				}
			}
		}
	}
}

func errorName(pass *analysis.Pass, name *ast.Ident) {
	prefix := "err"
	if name.IsExported() {
		prefix = "Err"
	}

	if !strings.HasPrefix(name.Name, prefix) {
		pass.Reportf(name.Pos(), "error var %s should have name of the form %sFoo", name.Name, prefix)
	}
}

func repeatedImports(pass *analysis.Pass, n ast.Node) {
	file, ok := n.(*ast.File)
	if !ok {
		return
	}

	imports := make(map[string][]*ast.ImportSpec)

	for _, spec := range file.Imports {
		if spec.Name == nil || spec.Name.Name != "_" {
			imports[spec.Path.Value] = append(imports[spec.Path.Value], spec)
		}
	}

	for _, spec := range file.Imports {
		if all := imports[spec.Path.Value]; len(all) > 1 && all[0] == spec {
			path, _ := strconv.Unquote(spec.Path.Value) // the parser accepted it
			pass.Reportf(spec.Pos(), "package %q is being imported more than once", path)
		}
	}
}
