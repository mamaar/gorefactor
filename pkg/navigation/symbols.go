package navigation

import (
	"cmp"
	"context"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"
	"unicode"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// SymbolKind says what a symbol is.
type SymbolKind string

const (
	FunctionSymbol  SymbolKind = "function"
	MethodSymbol    SymbolKind = "method"
	StructSymbol    SymbolKind = "struct"
	InterfaceSymbol SymbolKind = "interface"
	TypeSymbol      SymbolKind = "type" // any other type
	ConstantSymbol  SymbolKind = "constant"
	VariableSymbol  SymbolKind = "variable"
	FieldSymbol     SymbolKind = "field" // also what a type embeds
)

// Symbol is a declaration at package level, or a member of one.
type Symbol struct {
	Name     string
	Receiver string // of a method, as written
	Kind     SymbolKind
	Detail   string   // its type, shortened
	Whole    Location // the declaration, without its doc comment
	At       Location // the name
	Line     int      // of the name, counted from 1
	Column   int      // of the name, in bytes from 1
	Children []Symbol
}

// Outline returns what file, parsed into fset, declares, in its order. It
// reads the syntax alone, so the file need not type-check.
func Outline(fset *token.FileSet, file *ast.File) []Symbol {
	o := outliner{fset.File(file.FileStart)}

	var out []Symbol

	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			out = o.add(out, decl.Name, decl, o.function(decl))
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					out = o.add(out, spec.Name, spec, o.typed(spec.Type))
				case *ast.ValueSpec:
					out = o.values(out, spec, decl.Tok)
				}
			}
		}
	}

	return out
}

type outliner struct{ file *token.File }

// add appends s, named by name and declared by node, unless the name is blank,
// as that of a declaration the parser could not read.
func (o outliner) add(out []Symbol, name *ast.Ident, node ast.Node, s Symbol) []Symbol {
	if name.Name == "_" {
		return out
	}

	s.Name = name.Name
	s.At = o.location(name)
	s.Whole = o.location(node)
	// A broken declaration can end before its name does.
	s.Whole.Offset = min(s.Whole.Offset, s.At.Offset)
	s.Whole.End = max(s.Whole.End, s.At.End)

	at := o.file.PositionFor(name.Pos(), false)
	s.Line, s.Column = at.Line, at.Column

	return append(out, s)
}

func (o outliner) location(node ast.Node) Location {
	return Location{Path: o.file.Name(), Offset: o.file.Offset(node.Pos()), End: o.file.Offset(node.End())}
}

func (o outliner) function(decl *ast.FuncDecl) Symbol {
	s := Symbol{Kind: FunctionSymbol, Detail: gotypes.ExprString(decl.Type)}
	if decl.Recv != nil && len(decl.Recv.List) > 0 {
		s.Kind = MethodSymbol
		s.Receiver = gotypes.ExprString(decl.Recv.List[0].Type)
	}

	return s
}

func (o outliner) values(out []Symbol, spec *ast.ValueSpec, keyword token.Token) []Symbol {
	s := Symbol{Kind: VariableSymbol}
	if keyword == token.CONST {
		s.Kind = ConstantSymbol
	}

	if spec.Type != nil {
		t := o.typed(spec.Type)
		s.Detail, s.Children = t.Detail, t.Children
	}

	for _, name := range spec.Names {
		out = o.add(out, name, spec, s)
	}

	return out
}

// typed describes a type as written.
func (o outliner) typed(expr ast.Expr) Symbol {
	switch expr := expr.(type) {
	case *ast.StructType:
		return composite(StructSymbol, "struct", o.members(expr.Fields, FieldSymbol))
	case *ast.InterfaceType:
		return composite(InterfaceSymbol, "interface", o.members(expr.Methods, MethodSymbol))
	}

	return Symbol{Kind: TypeSymbol, Detail: gotypes.ExprString(expr)}
}

func composite(kind SymbolKind, keyword string, members []Symbol) Symbol {
	body := "{}"
	if len(members) > 0 {
		body = "{...}"
	}

	return Symbol{Kind: kind, Detail: keyword + body, Children: members}
}

// members returns the fields of a struct, or the methods of an interface, whose
// named fields are of kind.
func (o outliner) members(fields *ast.FieldList, kind SymbolKind) []Symbol {
	var out []Symbol

	for _, field := range fields.List {
		t := o.typed(field.Type)

		if len(field.Names) > 0 {
			for _, name := range field.Names {
				out = o.add(out, name, field, Symbol{Kind: kind, Detail: t.Detail, Children: t.Children})
			}

			continue
		}

		// An embedded type is named by its identifier, and a type set as written.
		names := embeddedName(field.Type)
		if names == nil {
			names = []*ast.Ident{{NamePos: field.Type.Pos(), Name: t.Detail}}
		}

		embedded := Symbol{Kind: FieldSymbol, Detail: t.Detail, Children: t.Children}
		out = o.add(out, names[0], field.Type, embedded)
	}

	return out
}

// PackageFile is what one file of a package declares.
type PackageFile struct {
	Path    string
	Package string // the name in its package clause
	Symbols []Symbol
}

// PackageOutline returns the outline of each .go file in dir, whatever its
// build constraints.
func PackageOutline(v *analysis.View, dir string) []PackageFile {
	var out []PackageFile

	for _, f := range v.Sources().Dir(dir) {
		if f.AST == nil || f.AST.Name == nil {
			continue
		}

		out = append(out, PackageFile{Path: f.Path, Package: f.AST.Name.Name, Symbols: Outline(v.Workspace.FileSet, f.AST)})
	}

	return out
}

// FoundSymbol is a symbol of a search.
type FoundSymbol struct {
	Symbol         // Name is "Type.Name" for a member
	Package string // import path
}

// MaxFoundSymbols is how many symbols a search returns.
const MaxFoundSymbols = 100

// SearchSymbols returns the symbols of views' workspaces that hold the letters
// of query in order, whatever their case: those named query first, then those
// that start with it, then those whose words start with its parts, then the
// rest. A member is matched by its own name, or as "Type.Name" if query has a
// dot. total counts those found beyond MaxFoundSymbols too.
func SearchSymbols(ctx context.Context, views []*analysis.View, query string) (found []FoundSymbol, total int, err error) {
	s := search{query: []rune(strings.ToLower(query)), dotted: strings.Contains(query, ".")}

	for _, v := range views {
		tree := v.Sources()
		for _, dir := range tree.Dirs() {
			err := ctx.Err()
			if err != nil {
				return nil, 0, err
			}

			pkg := analysis.ComputeImportPath(v.Workspace, dir)
			for _, file := range PackageOutline(v, dir) {
				s.collect(pkg, "", file.Symbols)
			}
		}
	}

	slices.SortFunc(s.found, func(a, b match) int {
		return cmp.Or(
			cmp.Compare(a.rank, b.rank),
			cmp.Compare(a.length, b.length),
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.At.Path, b.At.Path),
			cmp.Compare(a.At.Offset, b.At.Offset),
		)
	})

	for _, m := range s.found[:min(len(s.found), MaxFoundSymbols)] {
		found = append(found, m.FoundSymbol)
	}

	return found, len(s.found), nil
}

type search struct {
	query  []rune
	dotted bool
	found  []match
}

type match struct {
	FoundSymbol
	rank   matchRank
	length int // of what matched
}

func (s *search) collect(pkg, container string, symbols []Symbol) {
	for _, symbol := range symbols {
		owner := container
		if symbol.Receiver != "" {
			owner = baseTypeName(symbol.Receiver)
		}

		own := symbol.Name
		if owner != "" {
			symbol.Name = owner + "." + own
		}

		matched := own
		if s.dotted {
			matched = symbol.Name
		}

		rank, ok := rankMatch(s.query, []rune(matched))
		if ok {
			s.found = append(s.found, match{Symbol: symbol, Package: pkg, rank: rank, length: len(matched)})
		}

		s.collect(pkg, symbol.Name, symbol.Children)
	}
}

// baseTypeName is the name of the type in a receiver such as "*List[E]".
func baseTypeName(receiver string) string {
	name, _, _ := strings.Cut(strings.Trim(receiver, "*()"), "[")
	return name
}

type matchRank int

const (
	exactMatch matchRank = iota
	prefixMatch
	wordMatch
	subsequenceMatch
)

// rankMatch reports how well name holds query, which is in lower case.
func rankMatch(query, name []rune) (matchRank, bool) {
	lower := []rune(strings.ToLower(string(name)))

	switch {
	case string(lower) == string(query):
		return exactMatch, true
	case strings.HasPrefix(string(lower), string(query)):
		return prefixMatch, true
	case matchesWords(query, name, lower):
		return wordMatch, true
	}

	next := 0
	for _, r := range lower {
		if next < len(query) && r == query[next] {
			next++
		}
	}

	return subsequenceMatch, next == len(query)
}

// matchesWords reports whether query, which is not empty, is made of the starts
// of words of name, in order.
func matchesWords(query, name, lower []rune) bool {
	// ends[j] is set when the query so far can end with name[j].
	var ends []bool

	for i, q := range query {
		next := make([]bool, len(name))
		matched, before := false, false // before: the query can end ahead of j

		for j := range name {
			continues := i > 0 && j > 0 && ends[j-1]
			starts := startsWord(name, j) && (i == 0 || before)
			next[j] = lower[j] == q && (continues || starts)
			matched = matched || next[j]
			before = before || (i > 0 && ends[j])
		}

		if !matched {
			return false
		}

		ends = next
	}

	return true
}

// startsWord reports whether a word of a mixed caps or underscored name starts at i.
func startsWord(name []rune, i int) bool {
	switch {
	case i == 0 || name[i-1] == '_' || name[i-1] == '.':
		return true
	case !unicode.IsUpper(name[i]):
		return false
	case !unicode.IsUpper(name[i-1]):
		return true
	}

	// The last capital of an acronym starts the word after it.
	return i+1 < len(name) && unicode.IsLower(name[i+1])
}

// Symbols searches the modules' workspaces. See SearchSymbols.
func (s *Snapshot) Symbols(ctx context.Context, query string) ([]FoundSymbol, error) {
	views := make([]*analysis.View, len(s.n.modules))
	for i, m := range s.n.modules {
		views[i] = m.set.Primary()
	}

	found, _, err := SearchSymbols(ctx, views, query)

	return found, err
}
