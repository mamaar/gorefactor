package refactor

import (
	"go/ast"
	"go/token"
	gotypes "go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/go/ast/inspector"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// unusedName is where a plan leaves a local variable or an import unused.
type unusedName struct {
	file   string
	offset int // in the file with the plan applied
}

// verifyWithoutUnused type-checks plan in v, after adding the removal of the
// local variables and imports that its changes leave unused. Calls whose
// result nothing reads are kept. What cannot be removed stays a new error. The
// packages in also are checked too, which a plan does not otherwise do for
// those it does not edit.
func verifyWithoutUnused(v *analysis.View, plan *types.RefactoringPlan, also ...*types.Package) *TypeCheckResult {
	planned := plan.Changes
	check := func() *TypeCheckResult {
		return verifyPlanTypes(v.Workspace, plan, v.Parser.Importer(), also...)
	}

	first := check()
	result := first
	files := make(map[string]*unusedInFile)

	for addUnused(v, files, plan.Changes, planned, result.unused) {
		plan.Changes = slices.Clone(planned)
		for _, path := range slices.Sorted(maps.Keys(files)) {
			plan.Changes = append(plan.Changes, files[path].removals()...)
		}

		result = check()
	}

	if len(result.NewErrors)-len(result.unused) > len(first.NewErrors)-len(first.unused) {
		plan.Changes = planned
		return first
	}

	return result
}

// addUnused records the declarations of unused, found with changes applied, in
// files. It reports whether any of them is new.
func addUnused(v *analysis.View, files map[string]*unusedInFile, changes, planned []types.Change, unused []unusedName) bool {
	added := false

	for _, name := range unused {
		f := files[name.file]
		if f == nil {
			e, err := newEvaluator(v.Workspace, name.file, v.Parser)
			if err != nil {
				continue // the type error stays
			}

			f = &unusedInFile{evaluator: e, vars: make(map[gotypes.Object]bool)}
			f.planned = slices.DeleteFunc(slices.Clone(planned), func(c types.Change) bool { return c.File != name.file })
			slices.SortFunc(f.planned, func(a, b types.Change) int { return a.Start - b.Start })

			files[name.file] = f
		}

		offset, ok := offsetBefore(changes, name)
		added = ok && f.add(offset) || added
	}

	return added
}

// offsetBefore returns the offset of name in its file before changes. ok is
// false when a change wrote it.
func offsetBefore(changes []types.Change, name unusedName) (offset int, ok bool) {
	offset = name.offset

	inFile := slices.DeleteFunc(slices.Clone(changes), func(c types.Change) bool { return c.File != name.file })
	slices.SortFunc(inFile, func(a, b types.Change) int { return a.Start - b.Start })

	for _, c := range inFile {
		if offset < c.Start {
			break
		}

		if offset < c.Start+len(c.NewText) {
			return 0, false
		}

		offset += c.End - c.Start - len(c.NewText)
	}

	return offset, true
}

// unusedInFile holds the local variables and imports of a file that nothing reads
// once planned is applied.
type unusedInFile struct {
	*evaluator
	planned []types.Change // of the file, in source order
	vars    map[gotypes.Object]bool
	imports []*ast.ImportSpec
	guards  []*ast.AssignStmt // of type switches, each declaring an unused variable
	out     []types.Change
}

// add records the variable or import declared at offset and reports whether it
// is new.
func (f *unusedInFile) add(offset int) bool {
	pos := f.ws.FileSet.File(f.file.AST.FileStart).Pos(offset)

	for _, spec := range f.file.AST.Imports {
		if spec.Pos() == pos && !slices.Contains(f.imports, spec) {
			f.imports = append(f.imports, spec)
			return true
		}
	}

	for c := range f.root.Preorder((*ast.Ident)(nil)) {
		id := c.Node().(*ast.Ident)

		if id.Pos() != pos {
			continue
		}

		obj := f.info.Defs[id]
		guard, ok := c.Parent().Node().(*ast.AssignStmt)

		switch {
		case obj != nil && !f.vars[obj]:
			f.vars[obj] = true
		case ok && obj == nil && c.Parent().ParentEdgeKind() == edge.TypeSwitchStmt_Assign && !slices.Contains(f.guards, guard):
			f.guards = append(f.guards, guard)
		default:
			return false
		}

		return true
	}

	return false
}

// removals returns the changes that remove the imports and variables. Of a
// variable only writes are left, since nothing reads it.
func (f *unusedInFile) removals() []types.Change {
	f.out = removeImportSpecs(f.ws, f.file, f.imports)

	for _, guard := range f.guards {
		f.cut(guard.Pos(), guard.Rhs[0].Pos())
	}

	for c := range f.root.Preorder((*ast.AssignStmt)(nil), (*ast.DeclStmt)(nil), (*ast.RangeStmt)(nil)) {
		switch n := c.Node().(type) {
		case *ast.AssignStmt:
			f.removeTargets(c, n)
		case *ast.DeclStmt:
			f.removeDeclared(c, n.Decl.(*ast.GenDecl))
		case *ast.RangeStmt:
			f.removeRangeVars(n)
		}
	}

	return f.out
}

// unusedVar reports whether expr is one of the variables and still there.
func (f *unusedInFile) unusedVar(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)

	return ok && f.vars[f.info.ObjectOf(id)] && !f.gone(id)
}

// gone reports whether the plan already replaces the source at n.
func (f *unusedInFile) gone(n ast.Node) bool {
	start, end := nodeOffsets(f.ws, n)

	return overlapsAny(types.Change{File: f.file.Path, Start: start, End: end}, f.planned)
}

func isBlank(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == "_"
}

func (f *unusedInFile) removeTargets(stmt inspector.Cursor, n *ast.AssignStmt) {
	if !slices.ContainsFunc(n.Lhs, f.unusedVar) {
		return
	}

	declares, all := false, true

	for _, lhs := range n.Lhs {
		if isBlank(lhs) || f.gone(lhs) || f.unusedVar(lhs) {
			continue
		}

		id, ok := lhs.(*ast.Ident)
		declares = declares || ok && f.info.Defs[id] != nil
		all = false
	}

	if all {
		f.removeWrite(stmt, n, n.Lhs, n.Rhs)
		return
	}

	f.blank(n.Lhs)

	if n.Tok == token.DEFINE && !declares {
		f.replace(n.TokPos, n.TokPos+token.Pos(len(token.DEFINE.String())), token.ASSIGN.String())
	}
}

func (f *unusedInFile) removeDeclared(stmt inspector.Cursor, decl *ast.GenDecl) {
	for _, s := range decl.Specs {
		spec, ok := s.(*ast.ValueSpec)
		if !ok {
			return // a type
		}

		names := make([]ast.Expr, len(spec.Names))
		for i, name := range spec.Names {
			names[i] = name
		}

		switch {
		case !slices.ContainsFunc(names, f.unusedVar):
		case len(decl.Specs) > 1 || slices.ContainsFunc(names, func(e ast.Expr) bool { return !isBlank(e) && !f.unusedVar(e) }):
			f.blank(names)
		default:
			f.removeWrite(stmt, stmt.Node(), names, spec.Values)
		}
	}
}

func (f *unusedInFile) removeRangeVars(n *ast.RangeStmt) {
	key := n.Key != nil && f.unusedVar(n.Key)
	value := n.Value != nil && f.unusedVar(n.Value)

	switch {
	case !key && !value:
	case value && !key && !isBlank(n.Key):
		f.cut(n.Key.End(), n.Value.End())
	case value || n.Value == nil:
		f.cut(n.Key.Pos(), n.Range)
	default:
		f.blank([]ast.Expr{n.Key})
	}
}

// blank puts _ in place of the variables among targets.
func (f *unusedInFile) blank(targets []ast.Expr) {
	for _, t := range targets {
		if f.unusedVar(t) {
			f.replace(t.Pos(), t.End(), "_")
		}
	}
}

// removeWrite removes n, the part of stmt that gives values to targets, none
// of which anything reads, and keeps the calls and receives in values.
//
// Ceiling: a value that would panic, as an index out of range, no longer does.
func (f *unusedInFile) removeWrite(stmt inspector.Cursor, n ast.Node, targets, values []ast.Expr) {
	runsCode := slices.ContainsFunc(values, func(v ast.Expr) bool { return f.effectsOf(v)[runs] })

	switch {
	case inStmtList(stmt) && !f.gone(n) && !runsCode:
		_, end := nodeOffsets(f.ws, n)
		start, end := f.offset(n.Pos()), pastTrailingLineComment(f.file.OriginalContent, end)
		start, end = wholeLines(f.file.OriginalContent, start, end)
		f.change(start, end, "")
	case len(values) == 1 && f.isStatement(values[0]):
		f.cut(n.Pos(), values[0].Pos())
	case len(values) > 0:
		f.replace(n.Pos(), values[0].Pos(), strings.Repeat("_, ", len(targets)-1)+"_ = ")
	}
}

// isStatement reports whether expr can stand as a statement, and the plan does
// not put another expression in its place.
func (f *unusedInFile) isStatement(expr ast.Expr) bool {
	start, end := nodeOffsets(f.ws, expr)
	if slices.ContainsFunc(f.planned, func(c types.Change) bool { return c.Start <= start && end <= c.End }) {
		return false
	}

	switch e := ast.Unparen(expr).(type) {
	case *ast.CallExpr:
		fun := f.info.Types[e.Fun]
		return !fun.IsType() && !fun.IsBuiltin()
	case *ast.UnaryExpr:
		return e.Op == token.ARROW
	}

	return false
}

// inStmtList reports whether stmt is a statement among others.
func inStmtList(stmt inspector.Cursor) bool {
	switch stmt.ParentEdgeKind() {
	case edge.BlockStmt_List, edge.CaseClause_Body, edge.CommClause_Body:
		return true
	}

	return false
}

func (f *unusedInFile) offset(pos token.Pos) int { return f.ws.FileSet.Position(pos).Offset }

// cut deletes the source between from and to that the plan does not delete.
func (f *unusedInFile) cut(from, to token.Pos) {
	start, end := f.offset(from), f.offset(to)

	for _, c := range f.planned {
		if c.NewText == "" && start < c.End && c.Start < end {
			f.change(start, max(start, c.Start), "")
			start = c.End
		}
	}

	f.change(start, max(start, end), "")
}

func (f *unusedInFile) replace(from, to token.Pos, text string) {
	f.change(f.offset(from), f.offset(to), text)
}

func (f *unusedInFile) change(start, end int, text string) {
	if start == end {
		return
	}

	f.out = append(f.out, types.Change{
		File: f.file.Path, Start: start, End: end, OldText: string(f.file.OriginalContent[start:end]), NewText: text,
		Description: "Replace a variable that nothing uses any more",
	})
}
