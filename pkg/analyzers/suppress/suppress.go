// Package suppress tells analyzers which findings the source opts out of:
// those a //nolint comment covers and those in generated files.
package suppress

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/analysis"
)

// OwnAnalyzers is the name for all of gorefactor's own analyzers together, which
// golangci-lint knows as one plugin.
const OwnAnalyzers = "gorefactor"

// Data holds what the source of one package opts out of.
type Data struct {
	generated  map[string]bool         // by file name
	directives map[string][]*Directive // by file name

	// outside holds the directives of files the pass does not cover, which
	// cgocall and the passes over build-ignored files parse on their own. They
	// are not judged by Directives, as most passes never see those files.
	outside map[string][]*Directive

	mu sync.Mutex // guards generated, outside and Directive.used
}

// Directive is one //nolint comment and the lines it covers.
type Directive struct {
	Comment *ast.Comment
	Linters []string // lower case; nil covers every linter

	from, to int
	used     map[string]bool // the listed names, or "" for a bare directive
}

// Directives returns the directives of the files that are not generated.
func (d *Data) Directives() []*Directive {
	d.mu.Lock()
	defer d.mu.Unlock()

	var all []*Directive

	for name, directives := range d.directives {
		if !d.generated[name] {
			all = append(all, directives...)
		}
	}

	return all
}

// Used reports whether the directive suppressed a finding of the linter it
// lists, or any finding if it lists none and linter is "".
func (d *Data) Used(dir *Directive, linter string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	return dir.used[linter]
}

// Analyzer collects the //nolint comments and generated files of a package.
var Analyzer = &analysis.Analyzer{
	Name:             "suppress",
	RunDespiteErrors: true,
	Doc:              "collects //nolint comments and generated files for other analyzers",
	Run:              run,
	ResultType:       reflect.TypeFor[*Data](),
}

// At reports whether pass's analyzer must not report a finding at pos. The
// analyzer has to require Analyzer. It marks the directives covering pos as
// used, for nolintlint: before a finding is certain, ask Covered.
func At(pass *analysis.Pass, pos token.Pos) bool {
	return at(pass, pos, pass.Analyzer.Name, OwnAnalyzers)
}

// Covered is At for an analyzer that does not know yet whether there is a
// finding. It marks nothing: call At once there is one.
func Covered(pass *analysis.Pass, pos token.Pos) bool {
	d := pass.ResultOf[Analyzer].(*Data)
	p := pass.Fset.PositionFor(pos, false)

	d.mu.Lock()
	defer d.mu.Unlock()

	directives := d.of(p.Filename)

	return d.generated[p.Filename] || slices.ContainsFunc(directives, func(dir *Directive) bool {
		return dir.from <= p.Line && p.Line <= dir.to &&
			(dir.Linters == nil || slices.Contains(dir.Linters, strings.ToLower(pass.Analyzer.Name)) || slices.Contains(dir.Linters, OwnAnalyzers))
	})
}

// at reports whether a directive that lists one of linters covers pos.
func at(pass *analysis.Pass, pos token.Pos, linters ...string) bool {
	d := pass.ResultOf[Analyzer].(*Data)
	p := pass.Fset.PositionFor(pos, false)

	d.mu.Lock()
	defer d.mu.Unlock()

	found := d.of(p.Filename)
	suppressed := d.generated[p.Filename]

	for _, dir := range found {
		if p.Line < dir.from || dir.to < p.Line {
			continue
		}

		if dir.Linters == nil {
			dir.used[""] = true
			suppressed = true
		}

		for _, linter := range linters {
			linter = strings.ToLower(linter)
			if slices.Contains(dir.Linters, linter) {
				dir.used[linter] = true
				suppressed = true
			}
		}
	}

	return suppressed
}

// of returns the directives of the named file, reading a Go file that is not of
// the pass as the analyzer reporting on it did: from disk. d.mu must be held.
func (d *Data) of(name string) []*Directive {
	if directives, ok := d.directives[name]; ok {
		return directives
	}

	if directives, ok := d.outside[name]; ok || !strings.HasSuffix(name, ".go") {
		return directives
	}

	var found []*Directive

	fset := token.NewFileSet()

	// A syntax error leaves a partial AST, a read error none: nothing to honour.
	file, _ := parser.ParseFile(fset, name, nil, parser.ParseComments|parser.SkipObjectResolution)
	if file != nil {
		found = directives(fset, file)
		d.generated[name] = ast.IsGenerated(file)
	}

	d.outside[name] = found

	return found
}

func run(pass *analysis.Pass) (any, error) {
	d := &Data{generated: make(map[string]bool), directives: make(map[string][]*Directive), outside: make(map[string][]*Directive)}

	for _, file := range pass.Files {
		name := pass.Fset.File(file.FileStart).Name()
		d.generated[name] = ast.IsGenerated(file)
		d.directives[name] = directives(pass.Fset, file)
	}

	return d, nil
}

// directives returns the //nolint comments of file. They cover lines by the
// rules of golangci-lint: its own, and all of a node that starts on the next
// line in the same column.
func directives(fset *token.FileSet, file *ast.File) []*Directive {
	var found []*Directive

	for _, group := range file.Comments {
		for _, c := range group.List {
			linters, ok := parse(c.Text)
			if !ok {
				continue
			}

			start, end := fset.PositionFor(group.Pos(), false), fset.PositionFor(group.End(), false)
			found = append(found, &Directive{
				Comment: c,
				Linters: linters,
				from:    start.Line,
				to:      max(end.Line, endOfNodeAt(fset, file, end.Line+1, start.Column)),
				used:    make(map[string]bool),
			})
		}
	}

	return found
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
