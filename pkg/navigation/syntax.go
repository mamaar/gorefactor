package navigation

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	importpath "path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
	modpath "golang.org/x/mod/module"
	"golang.org/x/tools/go/ast/astutil"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// syntax is the tree of one file, repaired where its text does not parse.
type syntax struct {
	file    *ast.File
	tok     *token.File
	content []byte
}

func (s *Snapshot) syntax(path string) (*syntax, error) {
	content, err := s.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("snapshot syntax: %w", err)
	}

	fset := token.NewFileSet()

	file, err := analysis.ParseRepaired(fset, path, content, parser.ParseComments|parser.SkipObjectResolution)
	if file == nil {
		return nil, fmt.Errorf("parse: %w", err)
	}

	return &syntax{file: file, tok: fset.File(file.FileStart), content: content}, nil
}

// FoldKind says what a fold hides.
type FoldKind string

const (
	CodeFold    FoldKind = ""
	CommentFold FoldKind = "comment"
	ImportFold  FoldKind = "imports"
)

// Fold is a range of bytes an editor can hide.
type Fold struct {
	Start, End int
	Kind       FoldKind
}

// Folds returns what can be folded in the file at path, by where it starts. With
// wholeLines, a bracket's last line stays.
func (s *Snapshot) Folds(path string, wholeLines bool) ([]Fold, error) {
	src, err := s.syntax(path)
	if err != nil {
		return nil, fmt.Errorf("snapshot folds: %w", err)
	}

	f := folder{syntax: src, wholeLines: wholeLines}

	for _, group := range src.file.Comments {
		f.comment(group)
	}

	ast.Inspect(src.file, func(node ast.Node) bool {
		f.node(node)
		return true
	})

	slices.SortFunc(f.folds, func(a, b Fold) int { return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(a.End, b.End)) })

	return f.folds, nil
}

type folder struct {
	*syntax

	wholeLines bool
	folds      []Fold
}

// comment folds a comment of several lines from the end of its first.
func (f *folder) comment(group *ast.CommentGroup) {
	if f.tok.Line(group.Pos()) == f.tok.Line(group.End()) {
		return
	}

	first := group.List[0]
	line, _, _ := strings.Cut(first.Text, "\n")

	from := f.tok.Offset(first.Pos()) + len(line)
	f.folds = append(f.folds, Fold{Start: from, End: min(f.tok.Offset(group.List[len(group.List)-1].End()), len(f.content)), Kind: CommentFold})
}

func (f *folder) node(node ast.Node) {
	switch n := node.(type) {
	case *ast.BlockStmt:
		f.brackets(n.Lbrace, n.Rbrace, CodeFold)
	case *ast.CaseClause:
		f.add(n.Colon+1, n.End(), CodeFold)
	case *ast.CommClause:
		f.add(n.Colon+1, n.End(), CodeFold)
	case *ast.CallExpr:
		f.brackets(n.Lparen, n.Rparen, CodeFold)
	case *ast.FieldList:
		f.brackets(n.Opening, n.Closing, CodeFold)
	case *ast.GenDecl:
		kind := CodeFold
		if n.Tok == token.IMPORT {
			kind = ImportFold
		}

		f.brackets(n.Lparen, n.Rparen, kind)
	case *ast.BasicLit:
		if n.Kind == token.STRING && len(n.Value) >= 2 && n.Value[0] == '`' && n.Value[len(n.Value)-1] == '`' {
			f.add(n.Pos(), n.End(), CodeFold)
		}
	case *ast.CompositeLit:
		f.brackets(n.Lbrace, n.Rbrace, CodeFold)
	}
}

// brackets folds what is between open and closing.
func (f *folder) brackets(open, closing token.Pos, kind FoldKind) {
	if !open.IsValid() || !closing.IsValid() || open+1 >= closing {
		return
	}

	if !f.wholeLines {
		f.add(open+1, closing, kind)
		return
	}

	before := f.tok.LineStart(f.tok.Line(closing)) - 1
	if before > open {
		f.add(open+1, before, kind)
	}
}

func (f *folder) add(from, to token.Pos, kind FoldKind) {
	// A tree of broken code may reach past the text.
	if !from.IsValid() || int(to) > f.tok.Base()+len(f.content) || from >= to {
		return
	}

	if f.wholeLines && f.tok.Line(from) == f.tok.Line(to) {
		return
	}

	f.folds = append(f.folds, Fold{Start: f.tok.Offset(from), End: f.tok.Offset(to), Kind: kind})
}

// Selections returns, for each offset of the file at path, the ranges of what
// encloses it, innermost first.
func (s *Snapshot) Selections(path string, offsets []int) ([][]Location, error) {
	src, err := s.syntax(path)
	if err != nil {
		return nil, fmt.Errorf("snapshot selections: %w", err)
	}

	out := make([][]Location, len(offsets))

	for i, offset := range offsets {
		pos := src.tok.Pos(offset)
		nodes, _ := astutil.PathEnclosingInterval(src.file, pos, pos)

		for _, node := range nodes {
			from, to := src.tok.Offset(node.Pos()), min(src.tok.Offset(node.End()), len(src.content))

			// The tree of the file starts at its package clause and ends with
			// what parsed, but every position is in the file.
			if _, whole := node.(*ast.File); whole {
				from, to = 0, len(src.content)
			}

			if from <= offset && offset <= to {
				out[i] = append(out[i], Location{Path: path, Offset: from, End: to})
			}
		}

		if len(out[i]) == 0 {
			out[i] = []Location{{Path: path, End: len(src.content)}}
		}
	}

	return out, nil
}

// Link is a range of a file that leads to a page.
type Link struct {
	Offset, End int
	Target      string
}

const docSite = "https://pkg.go.dev/"

var (
	webAddress = regexp.MustCompile(`https?://[^\s"'<>\\` + "`" + `]+`)
	issue      = regexp.MustCompile(`(\w+)/([\w-]+)#([0-9]+)`)
)

// Links returns the imports, web addresses and issues named in the file at
// path, but no import that GOPRIVATE matches.
func (s *Snapshot) Links(path string) ([]Link, error) {
	src, err := s.syntax(path)
	if err != nil {
		return nil, fmt.Errorf("snapshot links: %w", err)
	}

	private, err := s.n.goPrivate()
	if err != nil {
		return nil, fmt.Errorf("snapshot links: %w", err)
	}

	versions := s.moduleVersions(path)

	var out []Link

	imports := make(map[*ast.BasicLit]bool, len(src.file.Imports))

	for _, spec := range src.file.Imports {
		imports[spec.Path] = true

		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil || imported == "" || imported == "C" || modpath.MatchPrefixPatterns(private, imported) {
			continue
		}

		from := src.tok.Offset(spec.Path.Pos())
		out = append(out, Link{Offset: from + 1, End: from + len(spec.Path.Value) - 1, Target: docSite + versioned(imported, versions)})
	}

	ast.Inspect(src.file, func(node ast.Node) bool {
		lit, ok := node.(*ast.BasicLit)
		if ok && lit.Kind == token.STRING && !imports[lit] {
			out = linksIn(out, lit.Value, src.tok.Offset(lit.Pos()))
		}

		return true
	})

	for _, group := range src.file.Comments {
		for _, c := range group.List {
			out = linksIn(out, c.Text, src.tok.Offset(c.Pos()))
		}
	}

	slices.SortFunc(out, func(a, b Link) int { return cmp.Compare(a.Offset, b.Offset) })

	return out, nil
}

// linksIn adds the links of text, which is at offset.
func linksIn(out []Link, text string, offset int) []Link {
	for _, at := range webAddress.FindAllStringIndex(text, -1) {
		address := trimAddress(text[at[0]:at[1]])
		out = append(out, Link{Offset: offset + at[0], End: offset + at[0] + len(address), Target: address})
	}

	for _, at := range issue.FindAllStringSubmatchIndex(text, -1) {
		target := "https://github.com/" + text[at[2]:at[3]] + "/" + text[at[4]:at[5]] + "/issues/" + text[at[6]:at[7]]
		out = append(out, Link{Offset: offset + at[0], End: offset + at[1], Target: target})
	}

	return out
}

// trimAddress drops the punctuation that ends a sentence or closes a bracket
// around an address.
func trimAddress(address string) string {
	for {
		trimmed := strings.TrimRight(address, ".,;:!?")

		for _, pair := range []string{"()", "[]", "{}"} {
			if strings.HasSuffix(trimmed, pair[1:]) && strings.Count(trimmed, pair[1:]) > strings.Count(trimmed, pair[:1]) {
				trimmed = trimmed[:len(trimmed)-1]
			}
		}

		if trimmed == address {
			return address
		}

		address = trimmed
	}
}

// moduleVersions returns "path@version" of each module that the one around the
// file at path requires, by the path imports name it by.
func (s *Snapshot) moduleVersions(path string) map[string]string {
	mod := analysis.GoModFile(filepath.Dir(path))
	if mod == "" {
		return nil
	}

	content, err := s.ReadFile(mod)
	if err != nil {
		return nil // a link without a version still leads to the package
	}

	parsed, err := modfile.Parse(mod, content, nil)
	if err != nil {
		return nil // as above, for a go.mod being written
	}

	out := make(map[string]string, len(parsed.Require))
	for _, r := range parsed.Require {
		out[r.Mod.Path] = r.Mod.Path + "@" + r.Mod.Version
	}

	for _, r := range parsed.Replace {
		if out[r.Old.Path] != "" && r.New.Version != "" {
			out[r.Old.Path] = r.New.Path + "@" + r.New.Version
		}
	}

	return out
}

// versioned names the module of imported with its version, the longest module
// that holds it.
func versioned(imported string, versions map[string]string) string {
	for prefix := imported; prefix != "." && prefix != "/"; prefix = importpath.Dir(prefix) {
		with, ok := versions[prefix]
		if ok {
			return with + strings.TrimPrefix(imported, prefix)
		}
	}

	return imported
}
