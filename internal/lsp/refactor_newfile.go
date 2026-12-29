package lsp

import (
	"bytes"
	"go/ast"
	"go/token"
	"slices"
	"strconv"
	"strings"

	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/refactor/extractsig"
	"github.com/mamaar/gorefactor/pkg/types"
)

// movedDecls returns the declarations that the selection has whole, or the one
// whose name it is in with a type's methods and the functions returning it, and the names to
// move.
func (at *selected) movedDecls() (names []string, decls []ast.Node, ok bool) {
	var touched []ast.Decl

	whole := at.from < at.to

	for _, d := range at.file.Decls {
		from, to := at.offset(d.Pos()), at.offset(d.End())
		if from >= at.to || at.from >= to {
			continue
		}

		touched = append(touched, d)
		whole = whole && at.from <= from && to <= at.to
	}

	if !whole || len(touched) == 0 {
		return at.movedDecl()
	}

	for _, d := range touched {
		switch d := d.(type) {
		case *ast.FuncDecl:
			name, ok := funcName(d)
			if !ok {
				return nil, nil, false
			}

			names = append(names, name)
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				return nil, nil, false
			}

			for _, spec := range d.Specs {
				declared := specNames(spec)
				// A spec of blank names alone would stay behind.
				if len(declared) == 0 {
					return nil, nil, false
				}

				names = append(names, declared...)
			}
		default:
			return nil, nil, false
		}

		decls = append(decls, d)
	}

	return names, decls, true
}

// movedDecl is movedDecls for the name at the selection.
func (at *selected) movedDecl() (names []string, decls []ast.Node, ok bool) {
	name, decl, ok := at.declaredName()
	if !ok {
		return nil, nil, false
	}

	switch d := decl.(type) {
	case *ast.FuncDecl:
		symbol, ok := funcName(d)
		if !ok {
			return nil, nil, false
		}

		return []string{symbol}, []ast.Node{d}, true
	case *ast.GenDecl:
		moved := refactor.DeclaredWith(d, name)

		var node ast.Node = d

		for _, spec := range d.Specs {
			// One spec of several goes alone, unless they go as one.
			if len(d.Specs) > 1 && spec.Pos() <= name.Pos() && name.End() <= spec.End() && len(moved) <= len(specNames(spec)) {
				node = spec
			}
		}

		decls = []ast.Node{node}

		for _, id := range moved {
			names = append(names, id.Name)

			if d.Tok != token.TYPE {
				continue
			}

			// A type takes what its own file declares for it.
			for _, fn := range refactor.DeclaredBeside(at.file, id.Name) {
				symbol, ok := funcName(fn)
				if ok && !slices.Contains(names, symbol) {
					names = append(names, symbol)
					decls = append(decls, fn)
				}
			}
		}

		return names, decls, true
	}

	return nil, nil, false
}

// funcName is the name fn moves by; init and blank functions do not move.
func funcName(fn *ast.FuncDecl) (string, bool) {
	name := fn.Name.Name

	if fn.Recv != nil {
		of := receiverName(fn)

		return of + "." + name, of != "" && name != "_"
	}

	return name, name != "init" && name != "_"
}

// specNames returns the names spec declares, but for blank ones.
func specNames(spec ast.Spec) []string {
	var idents []*ast.Ident

	switch s := spec.(type) {
	case *ast.TypeSpec:
		idents = []*ast.Ident{s.Name}
	case *ast.ValueSpec:
		idents = s.Names
	}

	var names []string

	for _, id := range idents {
		if id.Name != "_" {
			names = append(names, id.Name)
		}
	}

	return names
}

// ownLines reports whether nothing but comments shares the lines from one
// position to another.
func (at *selected) ownLines(from, to token.Pos) bool {
	start, end := at.offset(from), at.offset(to)
	before := at.content[bytes.LastIndexByte(at.content[:start], '\n')+1 : start]
	after, _, _ := bytes.Cut(at.content[end:], []byte("\n"))

	return extractsig.Blank(before) && extractsig.Blank(after)
}

// leavesNothing reports whether the file declares nothing besides names.
func (at *selected) leavesNothing(names []string) bool {
	for _, d := range at.file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			name, ok := funcName(d)
			if !ok || !slices.Contains(names, name) {
				return false
			}
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}

			for _, spec := range d.Specs {
				declared := specNames(spec)
				if len(declared) == 0 || slices.ContainsFunc(declared, func(n string) bool { return !slices.Contains(names, n) }) {
					return false
				}
			}
		}
	}

	return true
}

// embeds reports whether a //go:embed directive is in the doc of n or of what
// it holds; its files are found from the package, which the planner refuses.
func embeds(n ast.Node) bool {
	found := false

	ast.Inspect(n, func(n ast.Node) bool {
		group, ok := n.(*ast.CommentGroup)
		if ok {
			found = found || slices.ContainsFunc(group.List, func(c *ast.Comment) bool { return strings.HasPrefix(c.Text, "//go:embed") })
		}

		return !found
	})

	return found
}

// linksNames reports whether the file has a //go:linkname directive, which may
// belong to what moves and needs the file's import of unsafe.
func (at *selected) linksNames() bool {
	return slices.ContainsFunc(at.file.Comments, func(group *ast.CommentGroup) bool {
		return slices.ContainsFunc(group.List, func(c *ast.Comment) bool { return strings.HasPrefix(c.Text, "//go:linkname") })
	})
}

func extractToNewFile(at *selected) *refactoring {
	if !at.createsFiles || !at.defaultBuild || at.imports("C") || at.linksNames() || refactor.IsGeneratedSource(at.path, at.content) ||
		strings.HasSuffix(at.path, "_test.go") && strings.HasSuffix(at.file.Name.Name, "_test") {
		return nil
	}

	names, decls, ok := at.movedDecls()
	if !ok || len(names) == 0 {
		return nil
	}

	if at.leavesNothing(names) || slices.ContainsFunc(decls, func(n ast.Node) bool { return !at.ownLines(n.Pos(), n.End()) || embeds(n) }) {
		return nil
	}

	// A method of a type that moves is not counted apart from it.
	counted := slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		of, _, method := strings.Cut(name, ".")

		return method && slices.Contains(names, of)
	})

	title := "Move " + counted[0]
	if len(counted) > 1 {
		title += " and " + strconv.Itoa(len(counted)-1) + " more"
	}

	if len(counted) < len(names) {
		title += ", with methods,"
	}

	return &refactoring{title: title + " to a new file", prepare: planned(
		func(engine *refactor.DefaultEngine, _ *types.Workspace) (*types.RefactoringPlan, error) {
			return engine.MoveToNewFile(types.MoveToNewFileRequest{SourceFile: at.path, Names: names})
		})}
}
