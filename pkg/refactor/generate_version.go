package refactor

import (
	"go/ast"
	"go/token"
	gotypes "go/types"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/analysis/passes/stdversion"
	"golang.org/x/tools/go/ast/inspector"
)

// withoutTooNew leaves out the fields that the standard library has only since
// a later version of Go than pkg is at. What the library has when is known to
// the vet pass alone, which is given a file that uses each field.
func withoutTooNew(pkg *gotypes.Package, fields []*gotypes.Var) ([]*gotypes.Var, error) {
	uses := make(map[*ast.Ident]gotypes.Object, len(fields))
	names := make([]*ast.Ident, len(fields))

	for i, field := range fields {
		names[i] = &ast.Ident{NamePos: token.Pos(i + 1), Name: field.Name()}
		uses[names[i]] = field
	}

	file := &ast.File{
		Name:  ast.NewIdent(pkg.Name()),
		Decls: []ast.Decl{&ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: names}}}},
	}
	tooNew := make(map[token.Pos]bool)

	_, err := stdversion.Analyzer.Run(&analysis.Pass{
		Pkg:       pkg,
		TypesInfo: &gotypes.Info{Uses: uses, FileVersions: map[*ast.File]string{file: pkg.GoVersion()}},
		ResultOf:  map[*analysis.Analyzer]any{inspect.Analyzer: inspector.New([]*ast.File{file})},
		Report:    func(d analysis.Diagnostic) { tooNew[d.Pos] = true },
	})
	if err != nil {
		return nil, refuseGenerating("which fields the version of Go has is not known: %v", err)
	}

	var kept []*gotypes.Var

	for i, field := range fields {
		if !tooNew[names[i].Pos()] {
			kept = append(kept, field)
		}
	}

	return kept, nil
}
