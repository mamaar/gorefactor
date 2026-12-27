package staticcheck

import (
	"go/ast"
	"go/token"
	"go/types"
	"go/version"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// SA1019 reports uses of what another package documents as deprecated. What a
// package deprecates reaches its importers as facts.
var SA1019 = &analysis.Analyzer{
	Name:      "SA1019",
	Doc:       "uses of deprecated functions, types, variables, constants, fields and packages",
	Run:       deprecatedUses,
	FactTypes: []analysis.Fact{(*deprecation)(nil)},
}

// deprecation is the "Deprecated:" paragraph of a package's or an object's
// documentation.
type deprecation struct{ Note string }

func (*deprecation) AFact() {}

func (d *deprecation) String() string { return d.Note }

func deprecatedUses(pass *analysis.Pass) (any, error) {
	exportDeprecations(pass)

	for _, file := range pass.Files {
		for _, spec := range file.Imports {
			deprecatedImport(pass, spec)
		}

		for _, decl := range file.Decls {
			// A deprecated function may go on using what is deprecated.
			if fn, ok := decl.(*ast.FuncDecl); ok && note(fn.Doc) != "" {
				continue
			}

			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.SelectorExpr:
					deprecatedObject(pass, n.Pos(), pass.TypesInfo.Uses[n.Sel], pass.TypesInfo.Selections[n])
				case *ast.CompositeLit:
					deprecatedKeys(pass, n)
				}

				return true
			})
		}
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// note returns the paragraph of the documentation that starts with
// "Deprecated:", else "".
func note(docs ...*ast.CommentGroup) string {
	for _, doc := range docs {
		for paragraph := range strings.SplitSeq(doc.Text(), "\n\n") {
			if strings.HasPrefix(paragraph, "Deprecated: ") {
				return strings.TrimSpace(strings.ReplaceAll(paragraph, "\n", " "))
			}
		}
	}

	return ""
}

func exportDeprecations(pass *analysis.Pass) {
	export := func(names []*ast.Ident, docs ...*ast.CommentGroup) {
		text := note(docs...)
		if text == "" {
			return
		}

		for _, name := range names {
			if obj := pass.TypesInfo.Defs[name]; obj != nil && name.Name != "_" {
				pass.ExportObjectFact(obj, &deprecation{text})
			}
		}
	}

	for _, file := range pass.Files {
		// analyzers.Run has no facts about packages.
		if text := note(file.Doc); text != "" && !inTest(pass, file.Pos()) && pass.ExportPackageFact != nil {
			pass.ExportPackageFact(&deprecation{text})
		}

		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				export([]*ast.Ident{decl.Name}, decl.Doc)
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.ValueSpec:
						export(spec.Names, decl.Doc, spec.Doc)
					case *ast.TypeSpec:
						export([]*ast.Ident{spec.Name}, decl.Doc, spec.Doc)
					}
				}
			}
		}

		// The fields of structs and the methods of interfaces.
		ast.Inspect(file, func(n ast.Node) bool {
			if field, ok := n.(*ast.Field); ok {
				export(field.Names, field.Doc)
			}

			return true
		})
	}
}

// foreign reports whether pkg is neither pass's package nor, for external
// tests, the package under test.
func foreign(pass *analysis.Pass, path string) bool {
	return path != strings.TrimSuffix(pass.Pkg.Path(), "_test") && path != pass.Pkg.Path()
}

func deprecatedImport(pass *analysis.Pass, spec *ast.ImportSpec) {
	path, _ := strconv.Unquote(spec.Path.Value) // the parser accepted it
	if pass.ImportPackageFact == nil || !foreign(pass, path) {
		return
	}

	for _, imported := range pass.Pkg.Imports() {
		var fact deprecation
		if imported.Path() == path && pass.ImportPackageFact(imported, &fact) {
			use(pass, spec.Pos(), path, fact.Note)
		}
	}
}

func deprecatedKeys(pass *analysis.Pass, literal *ast.CompositeLit) {
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}

		key, ok := pair.Key.(*ast.Ident)
		if !ok {
			continue
		}

		if field, ok := pass.TypesInfo.Uses[key].(*types.Var); ok && field.IsField() {
			report(pass, key.Pos(), field.Origin(), "("+types.TypeString(pass.TypesInfo.TypeOf(literal), nil)+")."+key.Name)
		}
	}
}

// deprecatedObject reports a selector that names something deprecated.
func deprecatedObject(pass *analysis.Pass, pos token.Pos, obj types.Object, selection *types.Selection) {
	switch o := obj.(type) {
	case nil:
		return
	case *types.Func:
		obj = o.Origin()
	case *types.Var:
		obj = o.Origin()
	}

	if obj.Pkg() == nil {
		return
	}

	name := obj.Pkg().Path() + "." + obj.Name()

	if selection != nil {
		receiver := selection.Recv()
		if pointer, ok := receiver.(*types.Pointer); ok {
			receiver = pointer.Elem()
		}

		name = "(" + types.TypeString(receiver, nil) + ")." + obj.Name()
	}

	report(pass, pos, obj, name)
}

func report(pass *analysis.Pass, pos token.Pos, obj types.Object, name string) {
	var fact deprecation
	if foreign(pass, obj.Pkg().Path()) && pass.ImportObjectFact(obj, &fact) {
		use(pass, pos, name, fact.Note)
	}
}

var asOf = regexp.MustCompile(`As of Go (1\.\d+)`)

// use reports a use of name, unless the note says that the replacement came with
// a Go later than the module's.
func use(pass *analysis.Pass, pos token.Pos, name, note string) {
	module := pass.Pkg.GoVersion()
	if m := asOf.FindStringSubmatch(note); m != nil && module != "" &&
		version.Compare(module, "go"+m[1]) < 0 {
		return
	}

	pass.Reportf(pos, "%s is deprecated: %s", name, strings.TrimPrefix(note, "Deprecated: "))
}
