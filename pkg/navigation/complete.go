package navigation

import (
	"context"
	"fmt"
	"go/token"
	"unicode"
	"unicode/utf8"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// CompletionKind says what a completion names.
type CompletionKind int

const (
	VariableCompletion CompletionKind = iota
	ConstantCompletion
	FunctionCompletion
	MethodCompletion
	FieldCompletion
	TypeCompletion
	StructCompletion
	InterfaceCompletion
	PackageCompletion
	KeywordCompletion
	LiteralCompletion
	PathCompletion
)

// Completion is a text that can be written at the place asked about.
type Completion struct {
	Label  string
	Kind   CompletionKind
	Detail string
	// Text replaces what is from Start to the end of what was typed of it.
	Text string
	// Snippet is Text with placeholders, in the protocol's syntax, or "".
	Snippet string
	Start   int
	// Import is the insertion that imports what Text names, or nil.
	Import *Insertion
	// Declared is where to read the documentation, or nil.
	Declared *DocPlace
}

// Insertion is text that goes in at an offset.
type Insertion struct {
	Offset int
	Text   string
}

// DocPlace is where a name is declared.
type DocPlace struct {
	Path         string
	Line, Column int
	Name         string
}

// Completions is what can be written at a place, the likeliest first.
type Completions struct {
	Items []Completion
	// Offset is where what was typed ends, and End where the name around it does.
	Offset, End int
	// Incomplete says that more would be listed for more letters.
	Incomplete bool
}

// maxCompletions bounds a list. What is cut is found by typing on.
const maxCompletions = 100

// Complete returns what can be written at offset of the file at path. The file
// need not parse or type-check.
func (s *Snapshot) Complete(ctx context.Context, path string, offset int) (*Completions, error) {
	err := ctx.Err()
	if err != nil {
		return nil, fmt.Errorf("snapshot complete: %w", err)
	}

	content, err := s.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("snapshot complete: %w", err)
	}

	start, end := nameAround(content, offset)
	q := &completion{
		s: s, ctx: ctx, path: path, content: content, offset: offset,
		start: start, end: end, prefix: string(content[start:offset]),
	}

	err = q.gather()
	if err != nil {
		return nil, fmt.Errorf("snapshot complete: %w", err)
	}

	return q.list(), nil
}

// nameAround returns the bounds of the identifier that offset is in or at the
// end of.
func nameAround(content []byte, offset int) (start, end int) {
	for start = offset; start > 0; {
		r, size := utf8.DecodeLastRune(content[:start])
		if !isNameRune(r) {
			break
		}

		start -= size
	}

	for end = offset; end < len(content); {
		r, size := utf8.DecodeRune(content[end:])
		if !isNameRune(r) {
			break
		}

		end += size
	}

	return start, end
}

func isNameRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// completion is one request.
type completion struct {
	s       *Snapshot
	ctx     context.Context
	path    string
	content []byte

	offset     int
	start, end int // of the name around offset
	prefix     string

	candidates []candidate
	incomplete bool

	scope *analysis.ImportScope // made when first needed
}

func (q *completion) gather() error {
	at := lexAt(q.content, q.offset)

	switch {
	case at.inImport:
		return q.importPaths(at)
	case at.quoted:
		return nil
	}

	first, _ := utf8.DecodeRuneInString(q.prefix)
	if unicode.IsDigit(first) {
		return nil
	}

	switch {
	case at.previous == token.PACKAGE:
		q.packageClauses()
		return nil
	case at.topLevel:
		q.keywords("func", "type", "var", "const", "import")
		return nil
	case at.closedIf:
		q.keywords("else")
		return nil
	case at.firstClause:
		q.keywords("case", "default")
		return nil
	}

	checked, err := q.check()
	if err != nil || checked == nil {
		return err
	}

	defer checked.release()

	return checked.gather()
}

// lexed is what the text before the offset says about it.
type lexed struct {
	quoted   bool // in a comment or a literal
	inImport bool // in the path of an import
	from, to int  // of that path, without quotes
	previous token.Token
	topLevel bool // at the start of a line outside every declaration
	closedIf bool // after the closing brace of an if, on its line

	firstClause bool // after the brace of a switch or select
}

// Documentation returns the doc comment of what is declared at p, or "".
func (s *Snapshot) Documentation(p DocPlace) string {
	m := s.n.moduleOf(p.Path)
	if m == nil && len(s.n.modules) > 0 {
		m = s.n.modules[0]
	}

	if m == nil {
		return ""
	}

	found, _ := DeclarationAt(m.set.Primary(), token.Position{Filename: p.Path, Line: p.Line, Column: p.Column}, p.Name)

	return found.Doc
}
