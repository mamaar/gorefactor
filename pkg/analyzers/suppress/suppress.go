// Package suppress tells analyzers which findings the source opts out of:
// those a //nolint comment covers and those in generated files.
package suppress

import (
	"go/ast"
	"go/token"
	"reflect"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// pluginName is what golangci-lint calls all analyzers together.
const pluginName = "gorefactor"

type data struct {
	generated map[string]bool        // by file name
	ranges    map[string][]lineRange // by file name
}

// lineRange is the lines one directive covers.
type lineRange struct {
	from, to int
	linters  []string // lower case; nil covers every linter
}

// Analyzer collects the //nolint comments and generated files of a package.
var Analyzer = &analysis.Analyzer{
	Name:             "suppress",
	RunDespiteErrors: true,
	Doc:              "collects //nolint comments and generated files for other analyzers",
	Run:              run,
	ResultType:       reflect.TypeFor[*data](),
}

// At reports whether pass's analyzer must not report a finding at pos. The
// analyzer has to require Analyzer.
func At(pass *analysis.Pass, pos token.Pos) bool {
	d := pass.ResultOf[Analyzer].(*data)
	p := pass.Fset.PositionFor(pos, false)

	return d.generated[p.Filename] || slices.ContainsFunc(d.ranges[p.Filename], func(r lineRange) bool {
		return r.from <= p.Line && p.Line <= r.to && r.covers(strings.ToLower(pass.Analyzer.Name))
	})
}

func (r lineRange) covers(linter string) bool {
	return r.linters == nil || slices.Contains(r.linters, linter) || slices.Contains(r.linters, pluginName)
}

func run(pass *analysis.Pass) (any, error) {
	d := &data{generated: make(map[string]bool), ranges: make(map[string][]lineRange)}

	for _, file := range pass.Files {
		name := pass.Fset.File(file.FileStart).Name()
		d.generated[name] = ast.IsGenerated(file)
		d.ranges[name] = directives(pass.Fset, file)
	}

	return d, nil
}

// directives returns the lines each //nolint comment of file covers, by the
// rules of golangci-lint: its own, and all of a node that starts on the next
// line in the same column.
func directives(fset *token.FileSet, file *ast.File) []lineRange {
	var ranges []lineRange

	for _, group := range file.Comments {
		for _, c := range group.List {
			linters, ok := parse(c.Text)
			if !ok {
				continue
			}

			start, end := fset.PositionFor(group.Pos(), false), fset.PositionFor(group.End(), false)
			ranges = append(ranges, lineRange{start.Line, max(end.Line, endOfNodeAt(fset, file, end.Line+1, start.Column)), linters})
		}
	}

	return ranges
}

// endOfNodeAt returns the last line of the largest node starting at line and
// column, or 0.
func endOfNodeAt(fset *token.FileSet, file *ast.File, line, column int) int {
	last := 0

	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			return false
		}

		start := fset.PositionFor(n.Pos(), false)
		if start.Line == line && start.Column == column {
			last = max(last, fset.PositionFor(n.End(), false).Line)
		}

		return true
	})

	return last
}

// parse returns the linters a //nolint comment names, nil for all of them.
func parse(comment string) (linters []string, ok bool) {
	rest, ok := strings.CutPrefix(strings.TrimLeft(comment, "/ "), "nolint")
	if !ok {
		return nil, false
	}

	names, listed := strings.CutPrefix(rest, ":")
	if !listed {
		return nil, rest == "" || rest[0] == ' '
	}

	names, _, _ = strings.Cut(names, "//")

	for name := range strings.SplitSeq(names, ",") {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "all" {
			return nil, true
		}

		linters = append(linters, name)
	}

	return linters, true
}
