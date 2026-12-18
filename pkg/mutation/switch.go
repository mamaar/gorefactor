package mutation

import (
	"bytes"
	_ "embed"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"path"
	"path/filepath"
	"slices"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

const switchName = "gorefactormut"

//go:embed gorefactormut/mut.go
var switchSource []byte

// switchPath is the import path the switches have in the module under test.
func switchPath(ws *types.Workspace) string { return path.Join(ws.Module.Path, "internal", switchName) }

// runtimeFiles returns the package the switches call, by the path it would
// have in the module of ws.
func runtimeFiles(ws *types.Workspace) (map[string][]byte, error) {
	if ws.Module == nil {
		return nil, fmt.Errorf("%s has no go.mod", ws.RootPath)
	}

	return map[string][]byte{filepath.Join(ws.RootPath, "internal", switchName, "mut.go"): switchSource}, nil
}

// switched is a package with every mutant in it, each behind a switch.
type switched struct {
	files       map[string][]byte // the changed files, by absolute path
	unsupported []int             // indices of the mutants that no switch compiles for
}

// newSwitched puts mutants, all of pkg, behind switches. The first gets the ID
// first, the next one first+1 and so on.
func newSwitched(ws *types.Workspace, pkg *types.Package, mutants []Mutant, first int) (*switched, error) {
	sw := &switched{files: make(map[string][]byte)}
	left := make(map[int]bool)

	for {
		byFile := make(map[string][]*choice)

		for i := range mutants {
			if !left[i] {
				name := filepath.Base(mutants[i].File)
				byFile[name] = append(byFile[name], &choice{Mutant: &mutants[i], index: i, id: first + i})
			}
		}

		clear(sw.files)

		var spans []*span

		for name, choices := range byFile {
			file := pkg.Files[name]
			w := &switchWriter{src: file.OriginalContent, path: file.Path, pos: newLineTable(file.OriginalContent)}
			sw.files[file.Path] = w.file(int(file.AST.Name.End()-file.AST.FileStart), switchPath(ws), choices)
			spans = append(spans, w.spans...)
		}

		broken, err := checkSwitched(ws, pkg, sw.files, spans)
		if err != nil {
			return nil, err
		}

		if len(broken) == 0 {
			return sw, nil
		}

		for _, i := range broken {
			left[i] = true
		}

		sw.unsupported = append(sw.unsupported, broken...)
		slices.Sort(sw.unsupported)
	}
}

// checkSwitched type-checks pkg with files in place of its own and returns the
// mutants whose switches have errors.
func checkSwitched(ws *types.Workspace, pkg *types.Package, files map[string][]byte, spans []*span) ([]int, error) {
	fset := token.NewFileSet()

	runtime, err := parser.ParseFile(fset, "mut.go", switchSource, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse the switch package: %w", err)
	}

	// Its imports are not resolved, and its signatures use none of them.
	conf := gotypes.Config{IgnoreFuncBodies: true, Error: func(error) {}}
	switches, _ := conf.Check(switchPath(ws), fset, []*ast.File{runtime}, nil)
	switches.MarkComplete()

	var parsed []*ast.File

	for name, file := range pkg.Files {
		content, ok := files[file.Path]
		if !ok {
			content = file.OriginalContent
		}

		f, err := parser.ParseFile(fset, name, content, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("the switches of %s do not parse: %w", file.Path, err)
		}

		parsed = append(parsed, f)
	}

	imports := importerOf(pkg.TypesPkg)
	imports[switchPath(ws)] = switches

	var (
		broken  []int
		outside error
	)

	checker := analysis.NewTypesConfig(imports, analysis.PackageGoVersion(ws, pkg.Dir), func(err error) {
		pos := fset.PositionFor(err.(gotypes.Error).Pos, false) //nolint:errorlint // the checker reports nothing else

		suspects := inferredOnLine(spans, pos)
		if len(suspects) > 0 {
			broken = append(broken, suspects...)
			return
		}

		s := innermost(spans, pos)
		switch {
		case s != nil:
			broken = append(broken, s.mutants...)
		case outside == nil:
			outside = err
		}
	})
	_, _ = checker.Check(pkg.ImportPath, fset, parsed, nil)

	if len(broken) == 0 && outside != nil {
		return nil, fmt.Errorf("the switches of %s do not compile: %w", pkg.ImportPath, outside)
	}

	slices.Sort(broken)

	return slices.Compact(broken), nil
}

// span is the code of one switch in the file written.
type span struct {
	file       string
	start, end int
	line       int // of start, in the file written
	mutants    []int
	inferred   bool // the call's type is left to the compiler, which may get it wrong
}

// inferredOnLine returns the mutants of the calls on the line of pos whose
// inferred type may be what does not fit there.
func inferredOnLine(spans []*span, pos token.Position) []int {
	var found []int

	for _, s := range spans {
		if s.inferred && s.file == pos.Filename && s.line == pos.Line {
			found = append(found, s.mutants...)
		}
	}

	return found
}

func innermost(spans []*span, pos token.Position) *span {
	var found *span

	for _, s := range spans {
		if s.file != pos.Filename || pos.Offset < s.start || pos.Offset >= s.end {
			continue
		}

		if found == nil || s.end-s.start < found.end-found.start {
			found = s
		}
	}

	return found
}

// choice is a mutant with the ID of its switch.
type choice struct {
	*Mutant

	index int // in the slice given to newSwitched
	id    int
}

// site is a range of the source with the mutants of exactly that range and the
// sites inside it.
type site struct {
	start, end int
	choices    []*choice
	inner      []*site
}

// nest arranges choices, whose ranges are nodes of one file, by containment.
func nest(choices []*choice) []*site {
	slices.SortStableFunc(choices, func(a, b *choice) int {
		if a.Start != b.Start {
			return a.Start - b.Start
		}

		return b.End - a.End
	})

	root := &site{end: int(^uint(0) >> 1)}
	open := []*site{root}

	for _, c := range choices {
		for c.Start >= open[len(open)-1].end {
			open = open[:len(open)-1]
		}

		around := open[len(open)-1]
		if around != root && around.start == c.Start && around.end == c.End {
			around.choices = append(around.choices, c)
			continue
		}

		s := &site{start: c.Start, end: c.End, choices: []*choice{c}}
		around.inner = append(around.inner, s)
		open = append(open, s)
	}

	return root.inner
}

// switchWriter writes a file with its mutants behind switches. Line directives
// keep the positions that the program and its failures report.
type switchWriter struct {
	src   []byte
	path  string
	pos   lineTable
	buf   bytes.Buffer
	spans []*span
}

// file returns the source with choices switched and the switch package
// imported on the line of the package clause, whose end is at clauseEnd.
func (w *switchWriter) file(clauseEnd int, importPath string, choices []*choice) []byte {
	w.buf.Write(w.src[:clauseEnd])
	fmt.Fprintf(&w.buf, "; import %s %q", switchName, importPath)
	w.copy(clauseEnd, len(w.src), nest(choices))

	return w.buf.Bytes()
}

// copy writes the source from start to end with the sites in it switched.
func (w *switchWriter) copy(start, end int, sites []*site) {
	for _, s := range sites {
		w.buf.Write(w.src[start:s.start])
		w.site(s)

		start = s.end
	}

	w.buf.Write(w.src[start:end])
}

func (w *switchWriter) site(s *site) {
	from := w.buf.Len()

	first := s.choices[0]
	switch {
	case first.operator > 0:
		w.arithmetic(s, first)
	case first.Operator == FlipComparison || first.Operator == SwapLogical || first.Operator == NegateCondition:
		w.boolean(s)
		w.line(s.end)
	default:
		w.statement(s)
		w.line(s.end)
	}

	written := &span{file: filepath.Base(w.path), start: from, end: w.buf.Len(), line: 1 + bytes.Count(w.buf.Bytes()[:from], []byte("\n"))}
	written.inferred = first.operator > 0 && first.basic == ""
	for _, c := range s.choices {
		written.mutants = append(written.mutants, c.index)
	}

	w.spans = append(w.spans, written)
}

// line makes the code written next count as the source at offset.
func (w *switchWriter) line(offset int) {
	line, column := w.pos.at(offset)
	fmt.Fprintf(&w.buf, "/*line %s:%d:%d*/", w.path, line, column)
}

// arithmetic writes an addition or a subtraction as a call.
func (w *switchWriter) arithmetic(s *site, c *choice) {
	at := s.start + c.operator
	split := slices.IndexFunc(s.inner, func(inner *site) bool { return inner.start > at })

	if split < 0 {
		split = len(s.inner)
	}

	name := "Add"
	if w.src[at] == '-' {
		name = "Sub"
	}

	// Untyped operands may take their type from around the call.
	if c.basic != "" {
		name += "[" + c.basic + "]"
	}

	fmt.Fprintf(&w.buf, "%s.%s(%d, ", switchName, name, c.id)
	w.copy(s.start, at, s.inner[:split])
	w.buf.WriteString(", ")
	w.copy(at+1, s.end, s.inner[split:])
	w.buf.WriteString(")")
}

// boolean writes a disjunction of which only the active alternative is evaluated.
func (w *switchWriter) boolean(s *site) {
	w.buf.WriteString("(")

	for _, c := range s.choices {
		fmt.Fprintf(&w.buf, "%s.On(%d) && (%s) || ", switchName, c.id, c.Mutated)
	}

	for _, c := range s.choices {
		fmt.Fprintf(&w.buf, "!%s.On(%d) && ", switchName, c.id)
	}

	w.buf.WriteString("(")
	w.line(s.start)
	w.copy(s.start, s.end, s.inner)
	w.buf.WriteString("))")
}

func (w *switchWriter) statement(s *site) {
	for _, c := range s.choices {
		fmt.Fprintf(&w.buf, "if %s.On(%d) { %s } else ", switchName, c.id, c.Mutated)
	}

	w.buf.WriteString("{ ")
	w.line(s.start)
	w.copy(s.start, s.end, s.inner)
	w.buf.WriteString(" }")
}

// lineTable holds the offset each line of a file starts at.
type lineTable []int

func newLineTable(src []byte) lineTable {
	starts := lineTable{0}

	for i, b := range src {
		if b == '\n' {
			starts = append(starts, i+1)
		}
	}

	return starts
}

func (t lineTable) at(offset int) (line, column int) {
	i, found := slices.BinarySearch(t, offset)
	if !found {
		i--
	}

	return i + 1, offset - t[i] + 1
}
