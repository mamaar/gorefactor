package refactor

import (
	"bytes"
	"fmt"
	"go/ast"
	"slices"
	"strings"

	pkgtypes "github.com/mamaar/gorefactor/pkg/types"
)

// byteRange is the range src[start:end].
type byteRange struct{ start, end int }

// fieldChanges returns one change for each struct or interface type that loses
// fields among targets, covering that type only. A type that is itself deleted
// needs none.
func fieldChanges(ws *pkgtypes.Workspace, targets []deletionTarget) []pkgtypes.Change {
	var out []pkgtypes.Change

	seen := make(map[*pkgtypes.File]bool)

	for _, t := range targets {
		if t.field == nil || seen[t.file] {
			continue
		}

		seen[t.file] = true
		c := newCutter(ws, t.file)

		ast.Inspect(t.file.AST, func(n ast.Node) bool {
			var list *ast.FieldList

			switch n := n.(type) {
			case *ast.StructType:
				list = n.Fields
			case *ast.InterfaceType:
				list = n.Methods
			}

			if list == nil {
				return true
			}

			lost := slices.DeleteFunc(slices.Clone(targets), func(u deletionTarget) bool {
				return u.file != t.file || u.field == nil || !slices.Contains(list.List, u.field)
			})
			if len(lost) > 0 && !insideOtherTarget(ws, targets, n, lost) {
				out = append(out, c.change(list, lost))
			}

			return true
		})
	}

	return out
}

// insideOtherTarget reports whether typ lies within a declaration among
// targets other than lost, the fields it loses: it goes with it.
func insideOtherTarget(ws *pkgtypes.Workspace, targets []deletionTarget, typ ast.Node, lost []deletionTarget) bool {
	typStart, typEnd := nodeOffsets(ws, typ)

	return slices.ContainsFunc(targets, func(t deletionTarget) bool {
		start, end := nodeOffsets(ws, t.node)
		return t.file == lost[0].file && !slices.Contains(lost, t) && start <= typStart && typEnd <= end
	})
}

// change returns the removal of the lost fields of list as one change from its
// first cut to its last, whose new text is the source between the cuts as it was.
// Braces with nothing but blanks left between them are emptied.
func (c *cutter) change(list *ast.FieldList, lost []deletionTarget) pkgtypes.Change {
	var (
		cuts   []byteRange
		fields []*ast.Field
		names  []string
		gone   = make(map[*ast.Ident]bool)
	)

	for _, t := range lost {
		names = append(names, t.symbol.Parent.Name+"."+t.symbol.Name)

		if !slices.Contains(fields, t.field) {
			fields = append(fields, t.field)
		}

		for _, name := range t.field.Names {
			gone[name] = gone[name] || name.Pos() == t.symbol.Position
		}
	}

	for _, f := range fields {
		cuts = append(cuts, c.fieldCuts(f, gone)...)
	}

	slices.SortFunc(cuts, func(a, b byteRange) int { return a.start - b.start })

	open, closing := c.ws.FileSet.Position(list.Opening).Offset, c.ws.FileSet.Position(list.Closing).Offset
	if len(bytes.Trim(c.without(open+1, closing, cuts), " \t\r\n;")) == 0 {
		cuts = []byteRange{{open + 1, closing}}
	}

	start := cuts[0].start
	end := slices.MaxFunc(cuts, func(a, b byteRange) int { return a.end - b.end }).end

	kind, what := "struct", "fields"
	if lost[0].isInterfaceMethod() {
		kind, what = "interface", "methods"
	}

	return pkgtypes.Change{
		File:    c.file.Path,
		Start:   start,
		End:     end,
		OldText: string(c.src[start:end]),
		NewText: string(c.without(start, end, cuts)),
		// "Replace" marks the change as a fragment for the syntax validator.
		Description: fmt.Sprintf("Replace %s text after removing %s %s", kind, what, strings.Join(names, ", ")),
	}
}

// cutter finds the ranges of a file's source that removing a field takes with it.
type cutter struct {
	ws   *pkgtypes.Workspace
	file *pkgtypes.File
	src  []byte
	// starts and ends map the offset a comment starts and ends at to the other
	// end of it; groupStarts does so for the ends of comment groups.
	starts, ends, groupStarts map[int]int
}

func newCutter(ws *pkgtypes.Workspace, file *pkgtypes.File) *cutter {
	c := &cutter{ws: ws, file: file, src: file.OriginalContent, starts: map[int]int{}, ends: map[int]int{}, groupStarts: map[int]int{}}

	for _, group := range file.AST.Comments {
		start, end := nodeOffsets(ws, group)
		c.groupStarts[end] = start

		for _, comment := range group.List {
			start, end := nodeOffsets(ws, comment)
			c.starts[start], c.ends[end] = end, start
		}
	}

	return c
}

// without returns src[from:to] with the cuts, sorted by start, removed.
func (c *cutter) without(from, to int, cuts []byteRange) []byte {
	var out []byte

	at := from

	for _, cut := range cuts {
		if cut.start >= at {
			out = append(out, c.src[at:min(cut.start, to)]...)
		}

		at = max(at, cut.end)
	}

	return append(out, c.src[min(at, to):to]...)
}

// fieldCuts returns what removing f takes with it: the names that are gone when
// others stay, else the whole field.
func (c *cutter) fieldCuts(f *ast.Field, gone map[*ast.Ident]bool) []byteRange {
	if !slices.ContainsFunc(f.Names, func(n *ast.Ident) bool { return !gone[n] }) {
		return []byteRange{c.wholeField(f)}
	}

	var cuts []byteRange

	for i := 0; i < len(f.Names); i++ {
		if !gone[f.Names[i]] {
			continue
		}

		j := i
		for j < len(f.Names) && gone[f.Names[j]] {
			j++
		}

		if j < len(f.Names) {
			cuts = append(cuts, byteRange{c.nameStart(f, i), c.nameStart(f, j)})
		} else {
			// The last names go with the comma after the name before them.
			_, end := nodeOffsets(c.ws, f.Names[j-1])
			cuts = append(cuts, byteRange{c.commaAfter(f.Names[i-1]), c.chainAfter(end)})
		}

		i = j
	}

	return cuts
}

// nameStart returns where the i-th name of f starts, with the comments right
// before it. A doc comment on the lines above it goes with it, but that of the
// field belongs to the first name's field.
func (c *cutter) nameStart(f *ast.Field, i int) int {
	start, _ := nodeOffsets(c.ws, f.Names[i])
	start = c.before(start)

	if i == 0 {
		return start
	}

	_, prev := nodeOffsets(c.ws, f.Names[i-1])

	above := bytes.TrimRight(c.src[:start], " \t\r\n")
	if first, ok := c.groupStarts[len(above)]; ok && first > prev && bytes.Contains(c.src[prev:first], []byte("\n")) && bytes.Count(c.src[len(above):start], []byte("\n")) == 1 {
		return first
	}

	return start
}

// wholeField returns the range to cut to remove f with its doc comment and the
// comments beside it: its lines when it has them to itself, else with the
// semicolon that separates it from its neighbour.
func (c *cutter) wholeField(f *ast.Field) byteRange {
	start, end := nodeOffsets(c.ws, f)
	start, end = c.before(start), c.after(end)

	if f.Doc != nil {
		first, _ := nodeOffsets(c.ws, f.Doc)
		start = min(start, first)
	}

	lineStart := bytes.LastIndexByte(c.src[:start], '\n') + 1
	lineEnd := len(c.src)

	if i := bytes.IndexByte(c.src[end:], '\n'); i >= 0 {
		lineEnd = end + i + 1
	}

	if len(bytes.TrimSpace(c.src[lineStart:start])) == 0 && len(bytes.Trim(c.src[end:lineEnd], " \t\r\n;")) == 0 {
		return byteRange{lineStart, lineEnd}
	}

	if semi := c.blanksAfter(end); semi < len(c.src) && c.src[semi] == ';' {
		return byteRange{start, c.blanksAfter(semi + 1)}
	}

	if semi := c.blanksBefore(start) - 1; semi >= 0 && c.src[semi] == ';' {
		return byteRange{semi, end}
	}

	return byteRange{start, end}
}

// before returns where the comments that end right before offset on its line start.
func (c *cutter) before(offset int) int {
	for {
		start, ok := c.ends[c.blanksBefore(offset)]
		if !ok {
			return offset
		}

		offset = start
	}
}

// chainAfter returns where the comments that start right after offset on its line end.
func (c *cutter) chainAfter(offset int) int {
	for {
		end, ok := c.starts[c.blanksAfter(offset)]
		if !ok {
			return offset
		}

		offset = end
	}
}

// after returns where the comments after offset end, and those after a
// semicolon that follows when they end the line.
func (c *cutter) after(offset int) int {
	offset = c.chainAfter(offset)

	semi := c.blanksAfter(offset)
	if semi >= len(c.src) || c.src[semi] != ';' {
		return offset
	}

	end := c.chainAfter(semi + 1)
	if rest := c.blanksAfter(end); end == semi+1 || rest < len(c.src) && c.src[rest] != '\n' && c.src[rest] != '\r' {
		return offset
	}

	return end
}

// commaAfter returns the offset of the comma that follows name, past comments.
func (c *cutter) commaAfter(name *ast.Ident) int {
	_, at := nodeOffsets(c.ws, name)

	for {
		at = len(c.src) - len(bytes.TrimLeft(c.src[at:], " \t\r\n"))

		end, ok := c.starts[at]
		if !ok {
			return at
		}

		at = end
	}
}

func (c *cutter) blanksAfter(at int) int { return len(c.src) - len(bytes.TrimLeft(c.src[at:], " \t")) }

func (c *cutter) blanksBefore(at int) int { return len(bytes.TrimRight(c.src[:at], " \t")) }
