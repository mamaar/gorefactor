package mutation

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// typeChecked returns the candidates that compile, and sets their LeavesUnused. It checks them all at once:
// each is a copy of its function, named _, beside the package's declarations.
func typeChecked(ws *types.Workspace, pkg *types.Package, found []*candidate) ([]*candidate, error) {
	fset := token.NewFileSet()

	var files []*ast.File

	for _, file := range pkg.Files {
		f, err := parser.ParseFile(fset, file.Path, file.OriginalContent, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse: %w", err)
		}

		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok {
				fn.Body = nil // the package is known to compile
			}
		}

		files = append(files, f)
	}

	byFile := make(map[*types.File][]*candidate)
	for _, c := range found {
		byFile[c.file] = append(byFile[c.file], c)
	}

	var copies []*copied

	for file, candidates := range byFile {
		f, cs, err := copyMutated(ws.FileSet, fset, file, candidates)
		if err != nil {
			return nil, err
		}

		files = append(files, f)
		copies = append(copies, cs...)
	}

	slices.SortFunc(copies, func(a, b *copied) int { return int(a.start - b.start) })

	at := func(pos token.Pos) *copied {
		i, _ := slices.BinarySearchFunc(copies, pos, func(c *copied, pos token.Pos) int { return int(c.end - pos) })
		if i == len(copies) || pos < copies[i].start {
			return nil // in the package's own declarations, where bodies and so uses of imports are missing
		}

		return copies[i]
	}

	conf := analysis.NewTypesConfig(importerOf(pkg.TypesPkg), analysis.PackageGoVersion(ws, pkg.Dir), func(err error) {
		terr := err.(gotypes.Error) //nolint:errorlint // the checker reports nothing else

		c := at(terr.Pos)
		switch {
		case c == nil:
		case strings.Contains(terr.Msg, "declared and not used"):
			c.LeavesUnused = true
		default:
			c.broken = true
		}
	})
	info := &gotypes.Info{Uses: make(map[*ast.Ident]gotypes.Object)}
	_, _ = conf.Check(pkg.ImportPath, fset, files, info)

	for id, obj := range info.Uses {
		name, ok := obj.(*gotypes.PkgName)
		if !ok {
			continue
		}

		c := at(id.Pos())
		if c != nil {
			c.imports[name.Name()]++
		}
	}

	uses := importUses(pkg)

	var kept []*candidate

	for _, c := range copies {
		if c.broken {
			continue
		}

		c.LeavesUnused = c.LeavesUnused || uses.orphanedBy(c)
		kept = append(kept, c.candidate)
	}

	return kept, nil
}

// copied is the mutated copy of a candidate's function.
type copied struct {
	*candidate

	start, end token.Pos
	broken     bool
	imports    map[string]int // uses of each import, by its name in the file
}

// copyMutated parses a file with the imports of file and, for each candidate,
// the function it is in with the mutation applied.
func copyMutated(original, fset *token.FileSet, file *types.File, candidates []*candidate) (*ast.File, []*copied, error) {
	offset := func(pos token.Pos) int { return original.PositionFor(pos, false).Offset }
	src := file.OriginalContent

	header := offset(file.AST.Name.End())
	for _, decl := range file.AST.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if ok && gen.Tok == token.IMPORT {
			header = offset(gen.End())
		}
	}

	var buf bytes.Buffer

	buf.Write(src[:header])

	starts := make([]int, len(candidates))

	for i, c := range candidates {
		buf.WriteString("\n\n")

		starts[i] = buf.Len()

		buf.Write(src[offset(c.decl.Pos()):offset(c.decl.Name.Pos())])
		buf.WriteString("_")
		buf.Write(src[offset(c.decl.Name.End()):c.Start])
		buf.WriteString(c.Mutated)
		buf.Write(src[c.End:offset(c.decl.End())])
	}

	f, err := parser.ParseFile(fset, file.Path, buf.Bytes(), parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, fmt.Errorf("a mutant of %s does not parse: %w", file.Path, err)
	}

	tf := fset.File(f.FileStart)
	copies := make([]*copied, len(candidates))

	for i, c := range candidates {
		end := buf.Len()
		if i+1 < len(starts) {
			end = starts[i+1] - 1
		}

		copies[i] = &copied{candidate: c, start: tf.Pos(starts[i]), end: tf.Pos(end), imports: make(map[string]int)}
	}

	return f, copies, nil
}

// importer resolves imports to the packages a checked package holds.
type importer map[string]*gotypes.Package

func importerOf(pkg *gotypes.Package) importer {
	imp := importer{"unsafe": gotypes.Unsafe}
	for _, p := range pkg.Imports() {
		imp[p.Path()] = p
	}

	return imp
}

func (imp importer) Import(path string) (*gotypes.Package, error) {
	p := imp[path]
	if p == nil {
		return nil, fmt.Errorf("%s is not imported", path)
	}

	return p, nil
}

// importCounts counts the uses of a package's imports, by file or function
// and the import's name.
type importCounts struct {
	file map[*ast.File]map[string]int
	decl map[*ast.FuncDecl]map[string]int
}

func importUses(pkg *types.Package) importCounts {
	uses := importCounts{make(map[*ast.File]map[string]int), make(map[*ast.FuncDecl]map[string]int)}

	count := func(n ast.Node) map[string]int {
		found := make(map[string]int)

		ast.Inspect(n, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}

			name, ok := pkg.TypesInfo.Uses[id].(*gotypes.PkgName)
			if ok {
				found[name.Name()]++
			}

			return true
		})

		return found
	}

	for _, file := range pkg.Files {
		uses.file[file.AST] = count(file.AST)

		for _, decl := range file.AST.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok {
				uses.decl[fn] = count(fn)
			}
		}
	}

	return uses
}

// orphanedBy reports whether c takes away the last use of an import. A dot
// import is not counted.
func (u importCounts) orphanedBy(c *copied) bool {
	for name, inDecl := range u.decl[c.decl] {
		if c.imports[name] == 0 && u.file[c.file.AST][name] == inDecl {
			return true
		}
	}

	return false
}
