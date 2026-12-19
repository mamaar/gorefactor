package refactor

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"slices"
	"strings"

	pkgtypes "github.com/mamaar/gorefactor/pkg/types"
)

// fieldChange is the removal of the fields of one struct or interface type.
type fieldChange struct {
	file   *pkgtypes.File
	change pkgtypes.Change
}

// fieldGroup holds the fields among the targets that one struct or interface
// type declares.
type fieldGroup struct {
	file    *pkgtypes.File
	typ     ast.Expr // the *ast.StructType or *ast.InterfaceType
	targets []deletionTarget
}

// fieldChanges returns one change for each struct or interface type that loses
// fields among targets, covering that type only. A type that is itself deleted
// needs none.
func fieldChanges(ws *pkgtypes.Workspace, targets []deletionTarget) []fieldChange {
	var groups []*fieldGroup

	for _, t := range targets {
		if t.field == nil {
			continue
		}

		typ := enclosingFieldType(t.file, t.field)
		if typ == nil {
			continue
		}

		i := slices.IndexFunc(groups, func(g *fieldGroup) bool { return g.typ == typ })
		if i < 0 {
			groups = append(groups, &fieldGroup{file: t.file, typ: typ})
			i = len(groups) - 1
		}

		groups[i].targets = append(groups[i].targets, t)
	}

	var out []fieldChange

	for _, g := range groups {
		if !insideOtherTarget(ws, targets, g) {
			out = append(out, fieldChange{g.file, g.change(ws)})
		}
	}

	return out
}

// enclosingFieldType returns the struct or interface type of file that lists field.
func enclosingFieldType(file *pkgtypes.File, field *ast.Field) ast.Expr {
	var found ast.Expr

	ast.Inspect(file.AST, func(n ast.Node) bool {
		var list *ast.FieldList

		switch n := n.(type) {
		case *ast.StructType:
			list = n.Fields
		case *ast.InterfaceType:
			list = n.Methods
		}

		if list != nil && slices.Contains(list.List, field) {
			found = n.(ast.Expr)
		}

		return found == nil
	})

	return found
}

// insideOtherTarget reports whether the type of g lies within a declaration
// among targets that g does not delete a field of: it goes with it.
func insideOtherTarget(ws *pkgtypes.Workspace, targets []deletionTarget, g *fieldGroup) bool {
	typStart, typEnd := nodeOffsets(ws, g.typ)

	for _, t := range targets {
		if t.file != g.file || slices.Contains(g.targets, t) {
			continue
		}

		start, end := nodeOffsets(ws, t.node)
		if start <= typStart && typEnd <= end {
			return true
		}
	}

	return false
}

// edit replaces content[start:end] with text.
type edit struct {
	start, end int
	text       string
}

// change returns the replacement of g's type with the fields removed and what
// is left of it formatted, trimmed to the span that differs from the original.
func (g *fieldGroup) change(ws *pkgtypes.Workspace) pkgtypes.Change {
	content := g.file.OriginalContent
	typStart, typEnd := nodeOffsets(ws, g.typ)

	edits := g.edits(ws)
	slices.SortFunc(edits, func(a, b edit) int { return a.start - b.start })

	var edited []byte

	at := typStart

	for _, e := range edits {
		if e.start < at {
			// Cuts of neighbouring fields can share a separator.
			e.start = at
			e.end = max(e.end, at)
		}

		edited = append(append(edited, content[at:e.start]...), e.text...)
		at = max(at, e.end)
	}

	edited = append(edited, content[at:typEnd]...)

	line := content[bytes.LastIndexByte(content[:typStart], '\n')+1:]
	indent := line[:len(line)-len(bytes.TrimLeft(line, " \t"))]
	formatted := formatFieldType(g.typ, edited, string(indent), bytes.Contains(content[typStart:typEnd], []byte("\r\n")))

	old := content[typStart:typEnd]
	prefix := 0

	for prefix < len(old) && prefix < len(formatted) && old[prefix] == formatted[prefix] {
		prefix++
	}

	suffix := 0
	for suffix < len(old)-prefix && suffix < len(formatted)-prefix &&
		old[len(old)-1-suffix] == formatted[len(formatted)-1-suffix] {
		suffix++
	}

	kind, what := "struct", "fields"
	if _, ok := g.typ.(*ast.InterfaceType); ok {
		kind, what = "interface", "methods"
	}

	names := make([]string, len(g.targets))
	for i, t := range g.targets {
		names[i] = t.symbol.Parent.Name + "." + t.symbol.Name
	}

	return pkgtypes.Change{
		File:    g.file.Path,
		Start:   typStart + prefix,
		End:     typEnd - suffix,
		OldText: string(old[prefix : len(old)-suffix]),
		NewText: string(formatted[prefix : len(formatted)-suffix]),
		// "Replace" marks the change as a fragment for the syntax validator.
		Description: fmt.Sprintf("Replace %s text after removing %s %s", kind, what, strings.Join(names, ", ")),
	}
}

// edits returns the removal of each field of g that loses a name: the field
// itself when all its names go, else its list of names.
func (g *fieldGroup) edits(ws *pkgtypes.Workspace) []edit {
	var (
		fields []*ast.Field
		gone   = make(map[*ast.Ident]bool)
	)

	for _, t := range g.targets {
		if !slices.Contains(fields, t.field) {
			fields = append(fields, t.field)
		}

		for _, name := range t.field.Names {
			if name.Pos() == t.symbol.Position {
				gone[name] = true
			}
		}
	}

	var edits []edit

	for _, f := range fields {
		var kept []string

		for _, name := range f.Names {
			if !gone[name] {
				kept = append(kept, name.Name)
			}
		}

		if len(kept) == 0 {
			start, end := fieldCutRange(ws, g.file.OriginalContent, f)
			edits = append(edits, edit{start: start, end: end})
			continue
		}

		start, _ := nodeOffsets(ws, f.Names[0])
		_, end := nodeOffsets(ws, f.Names[len(f.Names)-1])
		edits = append(edits, edit{start, end, strings.Join(kept, ", ")})
	}

	return edits
}

// formatFieldType returns the text of a struct or interface type with gofmt
// applied to it alone, indented as the line it starts on, with CRLF line
// ends when crlf is set. A type left with no fields is spelled with empty braces.
func formatFieldType(typ ast.Expr, text []byte, indent string, crlf bool) []byte {
	keyword := "struct"
	if _, ok := typ.(*ast.InterfaceType); ok {
		keyword = "interface"
	}

	text = bytes.ReplaceAll(text, []byte("\r\n"), []byte("\n"))

	open, closing := bytes.IndexByte(text, '{'), bytes.LastIndexByte(text, '}')
	if open >= 0 && closing > open && len(bytes.TrimSpace(text[open+1:closing])) == 0 {
		text = []byte(keyword + "{}")
	}

	const head = "package p\n\ntype _ "

	formatted, err := format.Source([]byte(head + string(text) + "\n"))
	if err == nil {
		text = bytes.TrimSuffix(bytes.TrimPrefix(formatted, []byte(head)), []byte("\n"))
	}

	if indent != "" {
		text = bytes.ReplaceAll(text, []byte("\n"), []byte("\n"+indent))
		text = bytes.ReplaceAll(text, []byte("\n"+indent+"\n"), []byte("\n\n"))
	}

	if crlf {
		text = bytes.ReplaceAll(text, []byte("\n"), []byte("\r\n"))
	}

	return text
}

// fieldCutRange returns the bytes to cut to delete field f from content,
// its doc comment and the comments beside it included: the whole of its lines
// when it has them to itself, else with the semicolon that separates it from
// its neighbour.
func fieldCutRange(ws *pkgtypes.Workspace, content []byte, f *ast.Field) (int, int) {
	first := f.Pos()
	if f.Doc != nil {
		first = f.Doc.Pos()
	}

	last := f.End()
	if f.Comment != nil {
		last = f.Comment.End()
	}

	start, end := ws.FileSet.Position(first).Offset, ws.FileSet.Position(last).Offset
	start, end = pastBlockComments(content, start, end)

	lineStart := start
	for lineStart > 0 && content[lineStart-1] != '\n' {
		lineStart--
	}

	lineEnd := end
	for lineEnd < len(content) && content[lineEnd] != '\n' {
		lineEnd++
	}

	if len(bytes.TrimSpace(content[lineStart:start])) > 0 || len(bytes.TrimSpace(content[end:lineEnd])) > 0 {
		return sameLineCutRange(content, start, end)
	}

	if end < len(content) && content[end] == '\r' {
		end++
	}

	if end < len(content) && content[end] == '\n' {
		end++
	}

	return lineStart, end
}

// pastBlockComments widens the cut of content[start:end], a field, over the
// /* */ comments on its line that belong to it: those right before it, and
// those after it up to the semicolon or the end of the line.
func pastBlockComments(content []byte, start, end int) (int, int) {
	for {
		i := start
		for i > 0 && (content[i-1] == ' ' || content[i-1] == '\t') {
			i--
		}

		if !bytes.HasSuffix(content[:i], []byte("*/")) {
			break
		}

		open := bytes.LastIndex(content[:i], []byte("/*"))
		if open < 0 || bytes.Contains(content[open:i], []byte("\n")) {
			break
		}

		start = open
	}

	i := end

	for {
		for i < len(content) && (content[i] == ' ' || content[i] == '\t') {
			i++
		}

		if !bytes.HasPrefix(content[i:], []byte("/*")) {
			break
		}

		closing := bytes.Index(content[i:], []byte("*/"))
		if closing < 0 || bytes.Contains(content[i:i+closing], []byte("\n")) {
			return start, end
		}

		i += closing + 2
	}

	if i == len(content) || strings.ContainsRune(";}\r\n", rune(content[i])) || bytes.HasPrefix(content[i:], []byte("//")) {
		end = i
	}

	return start, end
}

// sameLineCutRange widens the cut of content[start:end], a field that shares
// its line with other code, over the semicolon that separates it from its
// neighbour: the one after it, else the one before it.
func sameLineCutRange(content []byte, start, end int) (int, int) {
	next := end
	for next < len(content) && (content[next] == ' ' || content[next] == '\t') {
		next++
	}

	if next < len(content) && content[next] == ';' {
		next++
		for next < len(content) && (content[next] == ' ' || content[next] == '\t') {
			next++
		}

		return start, next
	}

	prev := start
	for prev > 0 && (content[prev-1] == ' ' || content[prev-1] == '\t') {
		prev--
	}

	if prev > 0 && content[prev-1] == ';' {
		return prev - 1, end
	}

	return start, end
}
