package refactor

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// MoveToNewFile moves declarations of a file to a new file beside it, named
// after the first, with its build constraint and license header. Only the named
// declarations move. It refuses when that would leave nothing in the file, run
// a variable's initializer in another order, or lose a comment.
func (e *DefaultEngine) MoveToNewFile(req types.MoveToNewFileRequest) (*types.RefactoringPlan, error) {
	ws := e.WorkspaceSet().Primary().Workspace

	source, pkg, err := ws.FindFile(req.SourceFile)
	if err != nil || source.Path != req.SourceFile || source.AST == nil {
		return nil, refuseMove("%s is not built under the default configuration, where moves are planned", filepath.Base(req.SourceFile))
	}

	why := newFileObstacle(source, pkg)
	if why != "" {
		return nil, refuseMove("%s", why)
	}

	resolver := quietResolver(ws)
	move := types.MoveSymbolRequest{ToPackage: pkg.Path, ToFileLike: source.Path}

	for _, name := range req.Names {
		symbol, err := resolver.ResolveSymbol(pkg, name)
		if err != nil || symbol.File != source.Path {
			return nil, refuseMove("%s is not the declaration of that name in the package's default build", name)
		}

		move.Symbols = append(move.Symbols, types.QualifiedSymbol{Package: pkg.Path, Name: name})
	}

	if len(move.Symbols) == 0 {
		return nil, refuseMove("there is no declaration to move")
	}

	move.ToFile, err = e.newFileFor(source.Path, req.Names[0])
	if err != nil {
		return nil, err
	}

	why, err = e.InitOrderObstacle(source.Path, move.ToFile, req.Names)
	if err != nil {
		return nil, err
	}

	if why != "" {
		return nil, refuseMove("%s, and files are initialized in the order of their names", why)
	}

	plan, err := e.MoveSymbolAcrossConfigs(move)
	if err != nil {
		return nil, err
	}

	err = checkMoveToNewFile(ws, source, plan)
	if err != nil {
		return nil, err
	}

	return plan, nil
}

func refuseMove(format string, args ...any) error {
	return &types.RefactorError{Type: types.InvalidOperation, Message: "cannot move to a new file: " + fmt.Sprintf(format, args...)}
}

// newFileObstacle explains why nothing can move out of file to a new one, or "".
func newFileObstacle(file *types.File, pkg *types.Package) string {
	name := filepath.Base(file.Path)

	switch {
	case file.AST.Name.Name != pkg.Name:
		return name + " is an external test file"
	case analysis.ConstraintOf(&analysis.SourceFile{Name: name, AST: file.AST}).Cgo:
		return name + ` imports "C", whose preamble cannot be split`
	}

	for _, group := range file.AST.Comments {
		for _, c := range group.List {
			if strings.HasPrefix(c.Text, "//go:linkname") {
				return name + " has a //go:linkname directive, which may belong to what moves"
			}
		}
	}

	return ""
}

// harmlessCalls are the functions that only make a value of their arguments.
var harmlessCalls = map[string]bool{
	"errors.New": true, "math/big.NewInt": true, "reflect.TypeFor": true, "regexp.MustCompile": true,
	"strings.NewReplacer": true, "strings.Repeat": true, "sync.OnceFunc": true, "sync.OnceValue": true,
	"sync.OnceValues": true, "time.Date": true,
	"html/template.Must": true, "html/template.New": true, "text/template.Must": true, "text/template.New": true,
}

// constantCalls are harmless on constants, as they call methods of other arguments.
var constantCalls = map[string]bool{"fmt.Errorf": true, "fmt.Sprint": true, "fmt.Sprintf": true}

// harmless reports whether call, its arguments aside, changes nothing outside
// its result.
func (e *evaluator) harmless(call *ast.CallExpr) bool {
	fn, receiver := calledFunc(e.info, call)
	if fn == nil || fn.Pkg() == nil {
		return false
	}

	// Parse changes the template it is called on, which here is its own.
	if receiver != nil {
		made, ok := ast.Unparen(receiver).(*ast.CallExpr)
		if !ok || fn.Name() != "Parse" || !strings.HasSuffix(fn.Pkg().Path(), "/template") {
			return false
		}

		maker, on := calledFunc(e.info, made)

		return maker != nil && on == nil && maker.Name() == "New" && maker.Pkg() == fn.Pkg()
	}

	name := fn.Pkg().Path() + "." + fn.Name()

	return harmlessCalls[name] || constantCalls[name] &&
		!slices.ContainsFunc(call.Args, func(arg ast.Expr) bool { return e.info.Types[arg].Value == nil })
}

// firstRun returns the first call or receive in expr that is not harmless, or nil.
func (e *evaluator) firstRun(expr ast.Expr) ast.Node {
	var found ast.Node

	e.visitEffects(expr, func(ast.Node) bool { return false }, func(n ast.Node, eff effect) {
		if found != nil || eff != runs {
			return
		}

		if call, ok := n.(*ast.CallExpr); ok && e.harmless(call) {
			return
		}

		found = n
	})

	return found
}

// buildOf says where the file is built: by its constraint, its name and whether
// it is a test.
func buildOf(path string, f *ast.File) string {
	name := filepath.Base(path)
	stem, test := strings.CutSuffix(name, "_test.go")

	if test {
		name = stem + ".go"
	}

	c := analysis.ConstraintOf(&analysis.SourceFile{Name: name, AST: f})

	expr := ""
	if c.Expr != nil {
		expr = c.Expr.String()
	}

	return fmt.Sprintf("%q %q %v %v", expr, c.Suffix, c.Cgo, test)
}

// newFileFor names a file that is not there yet, after the declaration name,
// built where the file at source is as far as names decide that.
func (e *DefaultEngine) newFileFor(source, name string) (string, error) {
	dir := filepath.Dir(source)

	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("name the new file: %w", err)
	}

	// Some file systems do not tell names apart by case.
	var taken []string
	for _, entry := range entries {
		taken = append(taken, strings.ToLower(entry.Name()))
	}

	for _, f := range e.WorkspaceSet().Sources().Dir(dir) {
		taken = append(taken, strings.ToLower(f.Name))
	}

	_, member, isMethod := strings.Cut(name, ".")
	if isMethod {
		name = member
	}

	base := strings.TrimLeft(snakeCase(name), "_")
	if base == "" {
		base = "declarations"
	}

	stem, test := strings.CutSuffix(filepath.Base(source), "_test.go")
	if !test {
		stem = strings.TrimSuffix(filepath.Base(source), ".go")
	}

	suffix := analysis.ConstraintOf(&analysis.SourceFile{Name: stem + ".go"}).Suffix

	ending := ".go"
	if test {
		ending = "_test.go"
	}

	if suffix != "" {
		ending = "_" + suffix + ending
	}

	// A number ends a name that would by itself say where the file is built.
	for n := 0; ; n++ {
		candidate := base
		if n > 0 {
			candidate += fmt.Sprint(n)
		}

		candidate += ending

		if !slices.Contains(taken, strings.ToLower(candidate)) && buildOf(candidate, nil) == buildOf(filepath.Base(source), nil) {
			return filepath.Join(dir, candidate), nil
		}
	}
}

// fileHeader returns what a file made beside file starts with: its build
// constraint and its license, without other directives.
func fileHeader(file *types.File) string {
	var header strings.Builder

	for _, group := range file.AST.Comments {
		if group.Pos() >= file.AST.Package {
			break
		}

		text := string(file.OriginalContent[group.Pos()-file.AST.FileStart : group.End()-file.AST.FileStart])
		documents := group == file.AST.Doc && strings.HasPrefix(group.Text(), "Package ")
		license := !documents && licenseMark.MatchString(text)

		var lines []string

		for line := range strings.SplitSeq(text, "\n") {
			line = strings.TrimSuffix(line, "\r")
			if constraint.IsGoBuild(line) || constraint.IsPlusBuild(line) || license && !directive.MatchString(line) {
				lines = append(lines, line)
			}
		}

		if len(lines) > 0 {
			header.WriteString(strings.Join(lines, "\n") + "\n\n")
		}
	}

	return header.String()
}

var (
	licenseMark = regexp.MustCompile(`(?i)copyright|license|\(c\)|©`)
	// directive matches a comment line that tells a tool something.
	directive = regexp.MustCompile(`^//([a-z0-9]+:[a-z0-9]|(nolint|line|export|extern)\b)`)
)

// checkMoveToNewFile refuses a plan that empties source, or leaves a file that
// does not parse or lacks a comment. Moves cut whole lines, which a comment or
// another declaration may share.
func checkMoveToNewFile(ws *types.Workspace, source *types.File, plan *types.RefactoringPlan) error {
	byFile := make(map[string][]types.Change)
	for _, c := range plan.Changes {
		byFile[c.File] = append(byFile[c.File], c)
	}

	var before, after []string

	for path, changes := range byFile {
		file, _, err := ws.FindFile(path)
		existing := err == nil && file.Path == path

		if existing {
			comments, err := commentsOf(path, file.OriginalContent)
			if err != nil {
				return fmt.Errorf("check the move: %w", err)
			}

			before = append(before, comments...)
		}

		if slices.ContainsFunc(changes, func(c types.Change) bool { return c.Delete }) {
			if path == source.Path {
				return refuseMove("nothing would be left in %s", filepath.Base(path))
			}

			continue
		}

		var content []byte
		if existing {
			content = file.OriginalContent
		}

		content, err = NewSerializer().ApplyChangesToContent(content, changes)
		if err != nil {
			return fmt.Errorf("check the move: %w", err)
		}

		comments, err := commentsOf(path, content)
		if err != nil {
			return refuseMove("%s would not parse; move the declarations by hand", filepath.Base(path))
		}

		after = append(after, comments...)
	}

	for _, comment := range before {
		i := slices.Index(after, comment)
		if i < 0 {
			return refuseMove("the comment %q would be lost", comment)
		}

		after = slices.Delete(after, i, i+1)
	}

	return nil
}

// commentsOf returns the comments of src outside its imports.
func commentsOf(path string, src []byte) ([]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ParseComments)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}

	var comments []string

	for _, group := range file.Comments {
		inImports := slices.ContainsFunc(file.Decls, func(d ast.Decl) bool {
			gen, ok := d.(*ast.GenDecl)
			if !ok || gen.Tok != token.IMPORT {
				return false
			}

			from := gen.Pos()
			if gen.Doc != nil {
				from = gen.Doc.Pos()
			}

			return group.Pos() >= from && group.End() <= gen.End()
		})

		for _, c := range group.List {
			if !inImports {
				comments = append(comments, c.Text)
			}
		}
	}

	return comments, nil
}

// DeclaredWith returns the names that move with name, declared by d: those of
// its group when that moves as one, else those of its spec.
func DeclaredWith(d *ast.GenDecl, name *ast.Ident) []*ast.Ident {
	for _, spec := range d.Specs {
		names := specNames(spec)
		if !slices.Contains(names, name) {
			continue
		}

		if vs, ok := spec.(*ast.ValueSpec); ok && d.Tok != token.TYPE {
			unit := valueUnit{decl: d, spec: vs, whole: wholeGroup(d)}

			return unit.names()
		}

		return names
	}

	return nil
}

// keepGroupsWhole makes one entry remove and copy each parenthesised
// declaration whose specs all move.
func keepGroupsWhole(moving []*movingSymbol) {
	byName := carriersByPos(moving)
	done := make(map[*types.File]bool)

	for _, m := range moving {
		if m.file == nil || m.file.AST == nil || done[m.file] {
			continue
		}

		done[m.file] = true

		for _, decl := range m.file.AST.Decls {
			d, ok := decl.(*ast.GenDecl)
			// A group that depends on its own order is one unit already.
			if !ok || !d.Lparen.IsValid() || len(d.Specs) < 2 || d.Tok == token.IMPORT || d.Tok != token.TYPE && !selfContained(d) {
				continue
			}

			members := movingSpecs(d, byName, m)
			if len(members) != len(d.Specs) {
				continue
			}

			first := slices.MinFunc(members, func(a, b *movingSymbol) int { return cmp.Compare(a.sym.Position, b.sym.Position) })
			start, end := groupLines(m.file, d)
			removal := lineRemoval(m.file, start, end, first.removal[0].Description)

			for _, member := range members {
				member.removal, member.sharedWith = nil, first
			}

			first.removal, first.sharedWith, first.group = []types.Change{removal}, nil, d
		}
	}
}

// groupLines is the 0-based line range [start, end) of d with its doc comment.
func groupLines(file *types.File, d *ast.GenDecl) (start, end int) {
	first := d.Pos()
	if d.Doc != nil {
		first = d.Doc.Pos()
	}

	return sourceLine(file, first), sourceLine(file, d.End()-1) + 1
}
