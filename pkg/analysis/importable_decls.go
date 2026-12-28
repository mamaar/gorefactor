package analysis

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"
)

// ImportedDecl is an exported declaration of a package, as written.
type ImportedDecl struct {
	Name      string
	Keyword   token.Token // FUNC, TYPE, VAR or CONST
	Signature string      // of a function, or the type written for the rest
	Params    []string    // of a function, the names, "" for one without
	At        token.Position
}

// All returns every package the directory can import, those of the preferred
// rank first and by path within one, each with the name it goes by.
func (s *ImportScope) All() (names []string, packages []Importable, err error) {
	listed := make(map[string]bool)

	for _, root := range s.roots {
		listing, err := s.listing(root)
		if err != nil {
			return nil, nil, fmt.Errorf("import scope all: %w", err)
		}

		for name := range listing {
			listed[name] = true
		}
	}

	type named struct {
		name string
		Importable
	}

	var all []named

	for name := range listed {
		found, err := s.Named(name)
		if err != nil {
			return nil, nil, fmt.Errorf("import scope all: %w", err)
		}

		for _, p := range found {
			all = append(all, named{name, p})
		}
	}

	slices.SortFunc(all, func(a, b named) int {
		if a.Rank != b.Rank {
			return int(a.Rank - b.Rank)
		}

		return strings.Compare(a.Path, b.Path)
	})

	for _, p := range all {
		names, packages = append(names, p.name), append(packages, p.Importable)
	}

	return names, packages, nil
}

// Declarations returns the exported functions, types, variables and constants
// that p declares in the configuration. It reads the syntax alone.
func (s *ImportScope) Declarations(p Importable) []ImportedDecl {
	var out []ImportedDecl

	fset := token.NewFileSet()

	for f := range s.files(p.dir, 0) {
		if !s.config.MatchesFile(f) {
			continue
		}

		// Parsed again: the set of what was parsed is not kept, and a position
		// needs it.
		file, _ := parser.ParseFile(fset, f.Path, f.Content, parser.SkipObjectResolution)
		if file != nil {
			out = appendExported(out, fset, file)
		}
	}

	return out
}

func appendExported(out []ImportedDecl, fset *token.FileSet, file *ast.File) []ImportedDecl {
	add := func(id *ast.Ident, d ImportedDecl) {
		if id.IsExported() {
			d.Name, d.At = id.Name, fset.Position(id.Pos())
			out = append(out, d)
		}
	}

	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			if decl.Recv == nil {
				add(decl.Name, ImportedDecl{Keyword: token.FUNC, Signature: gotypes.ExprString(decl.Type), Params: paramNames(decl.Type)})
			}
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					add(spec.Name, ImportedDecl{Keyword: token.TYPE, Signature: gotypes.ExprString(spec.Type)})
				case *ast.ValueSpec:
					d := ImportedDecl{Keyword: decl.Tok}
					if spec.Type != nil {
						d.Signature = gotypes.ExprString(spec.Type)
					}

					for _, name := range spec.Names {
						add(name, d)
					}
				}
			}
		}
	}

	return out
}

func paramNames(t *ast.FuncType) []string {
	var out []string

	for _, field := range t.Params.List {
		if len(field.Names) == 0 {
			out = append(out, "")
		}

		for _, name := range field.Names {
			out = append(out, name.Name)
		}
	}

	return out
}
