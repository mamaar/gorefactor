package navigation

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	gotypes "go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// marker stands for the name being completed.
const marker = "gorefactorCursor"

// checked is the file asked about with marker for the name at the offset,
// type-checked with its package.
type checked struct {
	*completion

	view  *analysis.View
	dir   string
	fset  *token.FileSet
	file  *ast.File
	files []*ast.File // of the package, file among them
	info  *gotypes.Info
	pkg   *gotypes.Package
	stack []ast.Node // from the file to the marker, nil without one
	pos   token.Pos  // of the marker
}

func (c *checked) release() { c.fset.RemoveFile(c.fset.File(c.file.FileStart)) }

// check returns nil when the file is in no module.
func (q *completion) check() (*checked, error) {
	m := q.s.n.moduleOf(q.path)
	if m == nil {
		return nil, nil //nolint:nilnil // nothing to complete from
	}

	view := m.set.Primary()

	pkg, ok, err := q.s.PackageOf(q.path)
	if err != nil {
		return nil, fmt.Errorf("completion check: %w", err)
	}

	if ok {
		view = pkg.View
	}

	c := &checked{completion: q, view: view, dir: filepath.Dir(q.path), fset: view.Workspace.FileSet}

	c.file = q.parse(c.fset)
	if c.file == nil || c.file.Name == nil {
		if c.file != nil {
			c.release()
		}

		return nil, nil //nolint:nilnil // not a Go file yet
	}

	c.files = c.packageFiles()
	c.info = &gotypes.Info{
		Types:     make(map[ast.Expr]gotypes.TypeAndValue),
		Defs:      make(map[*ast.Ident]gotypes.Object),
		Uses:      make(map[*ast.Ident]gotypes.Object),
		Implicits: make(map[ast.Node]gotypes.Object),
		Scopes:    make(map[ast.Node]*gotypes.Scope),
	}

	c.stack = pathTo(c.file, marker)
	if c.stack != nil {
		c.pos = c.stack[len(c.stack)-1].Pos()
	}

	importPath := analysis.ComputeImportPath(view.Workspace, c.dir)
	if strings.HasSuffix(c.file.Name.Name, "_test") {
		importPath += "_test"
	}

	err = q.ctx.Err()
	if err != nil {
		c.release()
		return nil, fmt.Errorf("completion check: %w", err)
	}

	c.pkg = view.CheckScratch(importPath, c.dir, c.bodiless(), c.info)

	return c, nil
}

// packageFiles returns the files checked with the one asked about, those of its
// package that it sees.
func (c *checked) packageFiles() []*ast.File {
	files := []*ast.File{c.file}

	pkg := c.view.Workspace.Packages[c.dir]
	if pkg == nil {
		return files
	}

	name := filepath.Base(c.path)
	all := maps.Clone(pkg.Files)

	if strings.HasSuffix(name, "_test.go") {
		maps.Copy(all, pkg.TestFiles)
	}

	for _, other := range slices.Sorted(maps.Keys(all)) {
		f := all[other].AST
		if other != name && f != nil && f.Name != nil && f.Name.Name == c.file.Name.Name {
			files = append(files, f)
		}
	}

	return files
}

// bodiless returns the files with the bodies of all functions but the one
// around the marker left out: no other can be seen from it, and checking them
// takes long.
func (c *checked) bodiless() []*ast.File {
	out := make([]*ast.File, len(c.files))

	for i, f := range c.files {
		copied := *f
		copied.Decls = slices.Clone(f.Decls)

		for j, decl := range copied.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || f == c.file && fn.Pos() <= c.pos && c.pos <= fn.End() {
				continue
			}

			without := *fn
			without.Body = nil
			copied.Decls[j] = &without
		}

		out[i] = &copied
	}

	return out
}

// parse returns the tree of the file with marker in place of the name, the
// rest of the statement closed where it takes that for the marker to be read.
func (q *completion) parse(fset *token.FileSet) *ast.File {
	head := slices.Concat(q.content[:q.start], []byte(marker))
	rest := q.content[q.end:]

	line, _, _ := bytes.Cut(rest, []byte("\n"))

	after := rest[len(line):]
	closing := closersFor(head, bracesOfLastLine)
	texts := [][]byte{slices.Concat(head, rest)}

	if bytes.HasSuffix(bytes.TrimSpace(line), []byte("{")) {
		texts = append(texts, slices.Concat(head, closing, []byte(" {"), after))
	}

	texts = append(texts,
		slices.Concat(head, closing, after),
		slices.Concat(head, closing, []byte(" {}"), after),
	)

	texts = append(texts,
		// An element on a line of its own.
		slices.Concat(head, []byte(","), rest),
		slices.Concat(head, closing, []byte(","), after),
		// A call after defer or go.
		slices.Concat(head, []byte("()"), rest),
		slices.Concat(head, closing, []byte("()"), after),
		// The first part of an if or switch, and the parts of a for.
		slices.Concat(head, closing, []byte("; true {}"), after),
		slices.Concat(head, closing, []byte("; ; {}"), after),
		slices.Concat(head, closing, []byte("; {}"), after),
	)

	before := head[bytes.LastIndexByte(head, '\n')+1:]

	// The key of a map waits for the type of its values.
	if bytes.Contains(before, []byte("map[")) {
		texts = append(texts, slices.Concat(head, closing, []byte(" int"), after))
	}

	// A case waits for its colon.
	if bytes.HasPrefix(bytes.TrimSpace(before), []byte("case ")) {
		texts = append(texts, slices.Concat(head, closing, []byte(":"), after))
	}

	const mode = parser.ParseComments | parser.SkipObjectResolution

	// The text that parses as it stands.
	for _, text := range texts {
		file, err := parser.ParseFile(fset, q.path, text, mode|parser.AllErrors)
		if err == nil {
			return file
		}

		if file != nil {
			fset.RemoveFile(fset.File(file.FileStart))
		}
	}

	var file *ast.File

	for i, text := range texts {
		if file != nil {
			fset.RemoveFile(fset.File(file.FileStart))
		}

		file, _ = analysis.ParseRepaired(fset, q.path, text, mode)
		if file != nil && (pathTo(file, marker) != nil || i == len(texts)-1) {
			break
		}
	}

	if file != nil && pathTo(file, marker) != nil {
		return file
	}

	// Several unfinished lines below can take the marker's with them.
	alone, err := parser.ParseFile(fset, q.path, blankedBelow(head, after), mode|parser.AllErrors)
	if err != nil {
		if alone != nil {
			fset.RemoveFile(fset.File(alone.FileStart))
		}

		return file
	}

	if file != nil {
		fset.RemoveFile(fset.File(file.FileStart))
	}

	return alone
}

// blankedBelow returns head and after, what follows its line, with the rest of
// the declaration around head blank and its brackets closed.
func blankedBelow(head, after []byte) []byte {
	end := bytes.Index(after, []byte("\n}"))
	closers := closersFor(head, everyBrace)

	// The declaration has its own brace, if it is there.
	if end < 0 {
		end = len(after)
	} else {
		closers = closers[:max(len(closers)-1, 0)]
	}

	below := bytes.Map(func(r rune) rune {
		if r == '\n' {
			return r
		}

		return ' '
	}, after[:end])

	return slices.Concat(head, closers, below, after[end:])
}

// Which of the braces left open closersFor closes.
const (
	bracesOfLastLine = iota
	everyBrace
)

// closersFor returns what closes the brackets that text leaves open in its last
// declaration, with those of braces that reach asks for.
func closersFor(text []byte, reach int) []byte {
	var (
		s     scanner.Scanner
		stack []opened
		ats   []int
	)

	file := token.NewFileSet().AddFile("", -1, len(text))
	s.Init(file, text, nil, 0)

	for {
		pos, tok, _ := s.Scan()
		if tok == token.EOF {
			break
		}

		switch tok {
		case token.FUNC:
			// A declaration closes all before it.
			at := file.Offset(pos)
			if at == 0 || text[at-1] == '\n' {
				stack, ats = stack[:0], ats[:0]
			}
		case token.LPAREN, token.LBRACK, token.LBRACE:
			stack, ats = append(stack, opened{kind: tok}), append(ats, file.Offset(pos))
		case token.RPAREN, token.RBRACK, token.RBRACE:
			if len(stack) > 0 {
				stack, ats = stack[:len(stack)-1], ats[:len(ats)-1]
			}
		}
	}

	lastLine := bytes.LastIndexByte(text, '\n') + 1

	var out []byte

	for i, open := range slices.Backward(stack) {
		switch {
		case open.kind == token.LPAREN:
			out = append(out, ')')
		case open.kind == token.LBRACK:
			out = append(out, ']')
		case reach == everyBrace || ats[i] >= lastLine:
			out = append(out, '}')
		default:
			return out
		}
	}

	return out
}

// pathTo returns the nodes from file to the identifier called name, or nil.
func pathTo(file *ast.File, name string) []ast.Node {
	var (
		stack []ast.Node
		found []ast.Node
	)

	ast.Inspect(file, func(n ast.Node) bool {
		if found != nil {
			return false
		}

		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}

		stack = append(stack, n)

		id, ok := n.(*ast.Ident)
		if ok && id.Name == name {
			found = slices.Clone(stack)
		}

		return true
	})

	return found
}
