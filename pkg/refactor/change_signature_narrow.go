package refactor

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"maps"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	pkgtypes "github.com/mamaar/gorefactor/pkg/types"
)

// narrowing changes one parameter or result from an interface to a concrete
// type that implements it, and drops the type assertions that makes redundant.
type narrowing struct {
	op   *ChangeSignatureOperation
	ws   *pkgtypes.Workspace
	decl *funcDecl
	fn   *gotypes.Func

	idx     int        // of the parameter or result
	field   *ast.Field // declares it
	name    int        // its index in field.Names
	newText string

	newType  string // as typeName gives it
	neverNil bool   // the function only returns addresses of literals
}

// typeName names t the same in every type check, where its identity differs.
func typeName(t gotypes.Type) string {
	if t == nil {
		return ""
	}

	return gotypes.TypeString(t, nil)
}

// planNarrow plans narrow_param and narrow_return. The type checker finds what
// becomes redundant or breaks: every package that can see the function is
// checked with the new signature.
func (op *ChangeSignatureOperation) planNarrow(ws *pkgtypes.Workspace, idx *analysis.ReferenceIndex, d *funcDecl, fn *gotypes.Func) (*pkgtypes.RefactoringPlan, error) {
	if d.Decl.Body == nil {
		return nil, fmt.Errorf("%s: %s has no body", op.subcommandName(), op.FunctionName)
	}

	err := op.checkUntiedMethod(ws, fn)
	if err != nil {
		return nil, err
	}

	n := &narrowing{op: op, ws: ws, decl: d, fn: fn}

	err = n.findTarget()
	if err != nil {
		return nil, err
	}

	n.refuseNilSources(idx)

	groups := groupsSeeing(ws, d.Pkg)

	before, err := n.check(groups, nil)
	if err != nil {
		return nil, err
	}

	var drops []pkgtypes.Change

	plan := &pkgtypes.RefactoringPlan{Reversible: true}

	for {
		plan.Changes = n.changes(drops)
		applied := append(n.newTypeImports(), plan.Changes...)

		after, err := n.check(groups, applied)
		if err != nil {
			return nil, err
		}

		err = n.resolveNewType(after, applied)
		if err != nil {
			return nil, err
		}

		more := n.redundantAssertions(before, after, applied)
		if len(more) > 0 {
			drops = append(drops, more...)
			continue
		}

		n.refuseNewErrors(before, after, applied)
		n.refuseNilUses(before, after, applied)

		break
	}

	err = op.refusalError()
	if err != nil {
		return nil, err
	}

	for _, g := range before {
		if len(g.errs) > 0 {
			plan.SkippedSites = append(plan.SkippedSites, n.uncheckedSite(g))
		}
	}

	for _, c := range plan.Changes {
		if !slices.Contains(plan.AffectedFiles, c.File) {
			plan.AffectedFiles = append(plan.AffectedFiles, c.File)
		}
	}

	op.recordAltered(d.Pkg, receiverTypeName(d.Decl), d.Decl.Name.Name, d.File.Path)
	op.buildImpactAnalysis(ws, plan, d.Decl, len(idx.CallSitesOf(fn)))

	return plan, nil
}

// findTarget finds the one parameter or result whose type the request changes.
func (n *narrowing) findTarget() error {
	list, find := n.decl.Decl.Type.Params, n.changedParam
	if n.op.NarrowReturn {
		list, find = n.decl.Decl.Type.Results, n.changedResult
	}

	err := find(signatureOf(n.decl.Decl.Type))
	if err != nil {
		return err
	}

	oldType := n.slot(n.fn.Signature())
	if !gotypes.IsInterface(oldType) {
		return fmt.Errorf("%s: %s is not an interface, so it cannot be narrowed to %s", n.op.subcommandName(), oldType, n.newText)
	}

	i := n.idx

	for _, f := range list.List {
		names := max(len(f.Names), 1)
		if i < names {
			n.field, n.name = f, i
			break
		}

		i -= names
	}

	return nil
}

func (n *narrowing) changedParam(old declSignature) error {
	if len(old.params) != len(n.op.NewParams) {
		return fmt.Errorf("narrow_param: params must list all %d parameters, got %d", len(old.params), len(n.op.NewParams))
	}

	n.idx = -1

	for i, p := range n.op.NewParams {
		if paramEqual(p, old.params[i]) {
			continue
		}

		if n.idx >= 0 || p.Name != old.params[i].Name {
			return errors.New("narrow_param: only one parameter may change, and only its type")
		}

		n.idx, n.newText = i, p.Type
	}

	if n.idx < 0 {
		return errors.New("narrow_param: no parameter changes type")
	}

	return nil
}

func (n *narrowing) changedResult(old declSignature) error {
	if len(old.returns) != len(n.op.NewReturns) {
		return fmt.Errorf("narrow_return: returns must list all %d results, got %d", len(old.returns), len(n.op.NewReturns))
	}

	n.idx = -1

	for i, ret := range n.op.NewReturns {
		if normalizeType(ret) == old.returns[i] {
			continue
		}

		if n.idx >= 0 {
			return errors.New("narrow_return: only one result may change")
		}

		n.idx, n.newText = i, ret
	}

	if n.idx < 0 {
		return errors.New("narrow_return: no result changes type")
	}

	return nil
}

// slot returns the type of the parameter or result in sig.
func (n *narrowing) slot(sig *gotypes.Signature) gotypes.Type {
	if n.op.NarrowReturn {
		return sig.Results().At(n.idx).Type()
	}

	return sig.Params().At(n.idx).Type()
}

// refuseNilSources refuses where the function is given or returns a nil
// interface: as a nil pointer it is no longer nil once stored in an interface.
func (n *narrowing) refuseNilSources(idx *analysis.ReferenceIndex) {
	if n.op.NarrowReturn {
		n.refuseNilReturns()
		return
	}

	for _, u := range idx.NonCallUsesOf(n.fn) {
		n.op.refuse(n.ws, u.Pos, fmt.Sprintf("%s is used as a func value, so what it is passed is unknown", n.fn.Name()))
	}

	for _, site := range idx.CallSitesOf(n.fn) {
		if n.idx < len(site.Call.Args) && isNilIdent(ast.Unparen(site.Call.Args[n.idx]), site.Pkg.TypesInfo) {
			n.op.refuse(n.ws, site.Call.Args[n.idx].Pos(), "the call passes nil, which would become a nil "+n.newText)
		}
	}
}

func (n *narrowing) refuseNilReturns() {
	info := n.decl.Pkg.TypesInfo
	n.neverNil = true

	var named gotypes.Object
	if len(n.field.Names) > 0 {
		named = info.Defs[n.field.Names[n.name]]
	}

	ast.Inspect(n.decl.Decl.Body, func(node ast.Node) bool {
		id, ok := node.(*ast.Ident)
		if !ok {
			return true
		}

		if named != nil && info.Uses[id] == named {
			n.op.refuse(n.ws, id.Pos(), "the named result "+id.Name+" starts as a nil interface, which would become a nil "+n.newText)
		}

		// Only a recover in the body itself is seen, not one in a function it defers.
		b, ok := info.Uses[id].(*gotypes.Builtin)
		if ok && b.Name() == "recover" {
			n.op.refuse(n.ws, id.Pos(), "after a recovered panic the function returns nil, which would become a nil "+n.newText)
		}

		return true
	})

	walkBodyForReturnStmts(n.decl.Decl.Body, func(ret *ast.ReturnStmt) {
		if len(ret.Results) == 0 {
			n.op.refuse(n.ws, ret.Pos(), "a bare return of a named result that may be nil")
			return
		}

		if len(ret.Results) <= n.idx {
			n.neverNil = false // return f()
			return
		}

		value := ast.Unparen(ret.Results[n.idx])
		if isNilIdent(value, info) {
			n.op.refuse(n.ws, value.Pos(), "returns nil, which would become a nil "+n.newText)
		}

		addr, ok := value.(*ast.UnaryExpr)
		if !ok || addr.Op != token.AND {
			n.neverNil = false
		}
	})
}

// changes returns the edits that narrow the signature and drop the assertions,
// with the imports that nothing uses any longer.
func (n *narrowing) changes(drops []pkgtypes.Change) []pkgtypes.Change {
	signature := n.signatureChange()

	n.op.removedSpans = append([]pkgtypes.Change{signature}, drops...)
	n.op.keptImports = nil

	for _, path := range n.newTypePaths() {
		n.op.keptImports = append(n.op.keptImports, keptImport{n.decl.File.Path, path})
	}

	var pruned pkgtypes.RefactoringPlan
	n.op.pruneRemovedImports(n.ws, &pruned)

	return slices.Concat([]pkgtypes.Change{signature}, drops, pruned.Changes)
}

// signatureChange replaces the type of the field, or splits the field when it
// declares several names.
func (n *narrowing) signatureChange() pkgtypes.Change {
	offset := func(p token.Pos) int { return n.ws.FileSet.Position(p).Offset }
	src := n.decl.File.OriginalContent
	start, end := offset(n.field.Type.Pos()), offset(n.field.Type.End())
	text := n.newText

	if len(n.field.Names) > 1 {
		old := string(src[start:end])
		start = offset(n.field.Pos())

		parts := make([]string, len(n.field.Names))
		for i, name := range n.field.Names {
			parts[i] = name.Name + " " + old
			if i == n.name {
				parts[i] = name.Name + " " + n.newText
			}
		}

		text = strings.Join(parts, ", ")
	}

	return pkgtypes.Change{
		File: n.decl.File.Path, Start: start, End: end, OldText: string(src[start:end]), NewText: text,
		Fragment: true, Description: fmt.Sprintf("Narrow the signature of %s", n.op.FunctionName),
	}
}

func (n *narrowing) newTypePaths() []string {
	var paths []string

	for _, q := range typeQualifiers([]string{n.newText}) {
		path := importPathFor(n.ws, q, n.decl.File.Path)
		if path != "" {
			paths = append(paths, path)
		}
	}

	return paths
}

// newTypeImports returns the imports the new type needs, which the planner adds
// to the plan once all declarations are changed.
func (n *narrowing) newTypeImports() []pkgtypes.Change {
	var out []pkgtypes.Change

	for _, path := range n.newTypePaths() {
		if hasImport(n.ws, n.decl.File.Path, path) {
			continue
		}

		c := GenerateAddImportChange(n.ws, n.decl.File.Path, "", path)
		if c != nil {
			out = append(out, *c)
		}
	}

	return out
}

// fileGroup is a set of files type-checked together as one package.
type fileGroup struct {
	path, goVersion string
	files           []*pkgtypes.File
	production      bool // what importers of path see
}

// groupsSeeing returns pkg and everything that imports it, directly or through
// other packages, dependencies first and tests last.
func groupsSeeing(ws *pkgtypes.Workspace, pkg *pkgtypes.Package) []fileGroup {
	byImport := packagesByImportPath(ws)
	sees := make(map[*pkgtypes.Package]bool)
	visited := make(map[*pkgtypes.Package]bool)
	imports := func(files []*pkgtypes.File) bool {
		return slices.ContainsFunc(workspaceImports(byImport, files), func(p *pkgtypes.Package) bool { return sees[p] })
	}

	var groups []fileGroup
	var visit func(p *pkgtypes.Package)

	visit = func(p *pkgtypes.Package) {
		if visited[p] {
			return
		}

		visited[p] = true

		production := slices.Collect(maps.Values(p.Files))
		for _, d := range workspaceImports(byImport, production) {
			visit(d)
		}

		sees[p] = p == pkg || imports(production)
		if sees[p] && len(production) > 0 {
			groups = append(groups, fileGroup{p.ImportPath, analysis.PackageGoVersion(ws, p.Dir), production, true})
		}
	}

	all := slices.SortedFunc(maps.Values(byImport), func(a, b *pkgtypes.Package) int { return cmp.Compare(a.ImportPath, b.ImportPath) })
	for _, p := range all {
		visit(p)
	}

	for _, p := range all {
		goVersion := analysis.PackageGoVersion(ws, p.Dir)
		inPackage, external := packageFileGroups(p)

		if len(inPackage) > len(p.Files) && (sees[p] || imports(inPackage)) {
			groups = append(groups, fileGroup{p.ImportPath, goVersion, inPackage, false})
		}

		if len(external) > 0 && (sees[p] || imports(external)) {
			groups = append(groups, fileGroup{p.ImportPath + "_test", goVersion, external, false})
		}
	}

	return groups
}

// checkedGroup is a fileGroup type-checked with some changes applied.
type checkedGroup struct {
	fset  *token.FileSet
	files []*ast.File
	info  *gotypes.Info
	errs  []error
}

// check type-checks groups with changes applied in memory.
func (n *narrowing) check(groups []fileGroup, changes []pkgtypes.Change) ([]checkedGroup, error) {
	if n.op.Importer == nil {
		return nil, fmt.Errorf("%s: no type information; the workspace must be type-checked first", n.op.subcommandName())
	}

	byFile := make(map[string][]pkgtypes.Change)
	for _, c := range changes {
		byFile[c.File] = append(byFile[c.File], c)
	}

	over := &overlayImporter{base: n.op.Importer, over: make(map[string]*gotypes.Package)}
	out := make([]checkedGroup, len(groups))

	for i, g := range groups {
		contents, err := applyPlanToFiles(g.files, byFile, NewSerializer())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n.op.subcommandName(), err)
		}

		c := checkedGroup{fset: token.NewFileSet()}

		c.files, err = parseAll(c.fset, contents)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n.op.subcommandName(), err)
		}

		c.info = &gotypes.Info{
			Types: make(map[ast.Expr]gotypes.TypeAndValue),
			Defs:  make(map[*ast.Ident]gotypes.Object),
			Uses:  make(map[*ast.Ident]gotypes.Object),
		}

		var checked *gotypes.Package

		checked, c.errs = checkPackageErrors(c.fset, over, g.path, g.goVersion, c.files, c.info)
		if g.production {
			over.over[g.path] = checked
		}

		out[i] = c
	}

	return out, nil
}

// resolveNewType reads the new type from the checked declaration.
func (n *narrowing) resolveNewType(after []checkedGroup, applied []pkgtypes.Change) error {
	if n.newType != "" {
		return nil
	}

	at := n.ws.FileSet.Position(n.decl.Decl.Name.Pos())
	origin := originOf(applied)

	for _, g := range after {
		for id, obj := range g.info.Defs {
			fn, ok := obj.(*gotypes.Func)
			if !ok || id.Name != n.decl.Decl.Name.Name {
				continue
			}

			pos := g.fset.Position(id.Pos())
			if pos.Filename != at.Filename || origin.start(pos) != at.Offset {
				continue
			}

			newType := n.slot(fn.Signature())
			if gotypes.IsInterface(newType) {
				return fmt.Errorf("%s: %s is an interface; the new type must be a concrete type", n.op.subcommandName(), n.newText)
			}

			n.newType = typeName(newType)

			return nil
		}
	}

	return fmt.Errorf("%s: no type information for %s", n.op.subcommandName(), n.op.FunctionName)
}

// origins maps positions in changed files back to the original ones.
type origins map[string][]pkgtypes.Change

func originOf(changes []pkgtypes.Change) origins {
	o := make(origins)
	for _, c := range changes {
		o[c.File] = append(o[c.File], c)
	}

	for _, cs := range o {
		slices.SortStableFunc(cs, func(a, b pkgtypes.Change) int {
			return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(a.End, b.End))
		})
	}

	return o
}

// start returns the original offset of the text starting at p, or -1 when a
// change wrote it.
func (o origins) start(p token.Position) int {
	shift := 0

	for _, c := range o[p.Filename] {
		written := c.Start + shift
		if p.Offset < written {
			break
		}

		if p.Offset < written+len(c.NewText) {
			return -1
		}

		shift += len(c.NewText) - (c.End - c.Start)
	}

	return p.Offset - shift
}

// end returns the original offset of the end of the text before p.
func (o origins) end(p token.Position) int {
	p.Offset--

	last := o.start(p)
	if last < 0 {
		return -1
	}

	return last + 1
}

// span is an expression in the original files.
type span struct {
	file       string
	start, end int
}

// isInterface reports whether e is a value, or a type, of interface type. Some
// expressions, such as package names, have no type.
func (g *checkedGroup) isInterface(e ast.Expr) bool {
	t := g.info.TypeOf(e)
	return t != nil && gotypes.IsInterface(t)
}

func (g *checkedGroup) spanOf(n ast.Node, origin origins) span {
	start, end := g.fset.Position(n.Pos()), g.fset.Position(n.End())
	return span{start.Filename, origin.start(start), origin.end(end)}
}

// redundantAssertions returns the changes that drop the assertions to the new
// type from values that now have it.
func (n *narrowing) redundantAssertions(before, after []checkedGroup, applied []pkgtypes.Change) []pkgtypes.Change {
	var out []pkgtypes.Change

	origin := originOf(applied)

	for i := range after {
		asserted := make(map[span]string) // by the span of the whole assertion

		before[i].assertions(func(e *ast.TypeAssertExpr, _ bool) {
			if before[i].isInterface(e.X) {
				asserted[before[i].spanOf(e, nil)] = typeName(before[i].info.TypeOf(e.Type))
			}
		})

		g := &after[i]
		g.assertions(func(e *ast.TypeAssertExpr, commaOk bool) {
			at := g.spanOf(e, origin)
			if typeName(g.info.TypeOf(e.X)) != n.newType || asserted[at] != n.newType {
				return
			}

			c := pkgtypes.Change{
				File: at.file, Start: g.spanOf(e.X, origin).end, End: at.end,
				Fragment: true, Description: "Drop the redundant type assertion",
			}
			if commaOk {
				c.NewText = ", true"
			}

			file, _, err := n.ws.FindFile(at.file)
			if err == nil {
				c.OldText = string(file.OriginalContent[c.Start:c.End])
			}

			if !slices.Contains(out, c) {
				out = append(out, c)
			}
		})
	}

	return out
}

// assertions calls f for every type assertion of g; commaOk is set when its
// second value is used.
func (g *checkedGroup) assertions(f func(e *ast.TypeAssertExpr, commaOk bool)) {
	twoValued := make(map[ast.Expr]bool)

	g.inspect(func(node ast.Node) {
		switch x := node.(type) {
		case *ast.AssignStmt:
			if len(x.Lhs) == 2 && len(x.Rhs) == 1 {
				twoValued[x.Rhs[0]] = true
			}
		case *ast.ValueSpec:
			if len(x.Names) == 2 && len(x.Values) == 1 {
				twoValued[x.Values[0]] = true
			}
		case *ast.TypeAssertExpr:
			if x.Type != nil {
				f(x, twoValued[x])
			}
		}
	})
}

func (g *checkedGroup) inspect(f func(ast.Node)) {
	for _, file := range g.files {
		ast.Inspect(file, func(node ast.Node) bool {
			if node != nil {
				f(node)
			}

			return true
		})
	}
}

// refuseNewErrors refuses each type error the changes introduce.
func (n *narrowing) refuseNewErrors(before, after []checkedGroup, applied []pkgtypes.Change) {
	origin := originOf(applied)

	for i, g := range after {
		known := normalizeErrorSet(before[i].errs)

		for _, err := range g.errs {
			key, full := normalizeTypeError(err)
			if known[key] {
				continue
			}

			terr, ok := errors.AsType[gotypes.Error](err)
			if !ok {
				n.addRefusal(siteRefusal{file: n.decl.File.Path, reason: full})
				continue
			}

			n.refuseAt(g.fset.Position(terr.Pos), origin, terr.Msg)
		}
	}
}

// refuseNilUses refuses where the narrowed value meets nil and the two kinds of
// nil may differ.
func (n *narrowing) refuseNilUses(before, after []checkedGroup, applied []pkgtypes.Change) {
	origin := originOf(applied)

	for i := range after {
		wasInterface := make(map[span]bool)

		before[i].inspect(func(node ast.Node) {
			e, ok := node.(ast.Expr)
			if ok && before[i].isInterface(e) {
				wasInterface[before[i].spanOf(e, nil)] = true
			}
		})

		g := &after[i]
		fresh := n.freshVariables(g)

		narrowed := func(e ast.Expr) bool {
			at := g.spanOf(e, origin)
			// Where an assertion was dropped, the value had the new type before too.
			asserted := slices.ContainsFunc(origin[at.file], func(c pkgtypes.Change) bool { return c.Start == at.end })

			return typeName(g.info.TypeOf(e)) == n.newType && wasInterface[at] && !asserted
		}

		compared, assigned := g.nilUses()
		for _, e := range compared {
			id, isVar := ast.Unparen(e).(*ast.Ident)
			if !narrowed(e) || n.neverNil && (isVar && fresh[g.info.Uses[id]] || n.isCall(g, e)) {
				continue
			}

			n.refuseAt(g.fset.Position(e.Pos()), origin, "the value is compared with nil, which a nil "+n.newText+" in the interface was not equal to")
		}

		for _, e := range assigned {
			if narrowed(e) {
				n.refuseAt(g.fset.Position(e.Pos()), origin, "the variable is assigned nil, which would become a nil "+n.newText)
			}
		}
	}
}

// nilUses returns the expressions of g compared with nil and those assigned nil.
func (g *checkedGroup) nilUses() (compared, assigned []ast.Expr) {
	isNil := func(e ast.Expr) bool { return isNilIdent(ast.Unparen(e), g.info) }

	g.inspect(func(node ast.Node) {
		switch x := node.(type) {
		case *ast.BinaryExpr:
			if isNil(x.Y) {
				compared = append(compared, x.X)
			} else if isNil(x.X) {
				compared = append(compared, x.Y)
			}
		case *ast.SwitchStmt:
			for _, s := range x.Body.List {
				if x.Tag != nil && slices.ContainsFunc(s.(*ast.CaseClause).List, isNil) {
					compared = append(compared, x.Tag)
				}
			}
		case *ast.AssignStmt:
			for i, r := range x.Rhs {
				if isNil(r) {
					assigned = append(assigned, x.Lhs[i])
				}
			}
		}
	})

	return compared, assigned
}

// freshVariables returns the variables of g that only ever hold what a call of
// the function returned.
func (n *narrowing) freshVariables(g *checkedGroup) map[gotypes.Object]bool {
	fresh := make(map[gotypes.Object]bool)

	var written []ast.Expr

	g.inspect(func(node ast.Node) {
		switch x := node.(type) {
		case *ast.AssignStmt:
			if x.Tok != token.DEFINE {
				written = append(written, x.Lhs...)
				return
			}

			for i, l := range x.Lhs {
				rhs := x.Rhs[min(i, len(x.Rhs)-1)]

				id, ok := l.(*ast.Ident)
				if !ok || !n.isCall(g, rhs) {
					written = append(written, l)
					continue
				}

				if g.info.Defs[id] != nil {
					fresh[g.info.Defs[id]] = true
				}
			}
		case *ast.RangeStmt:
			written = append(written, x.Key, x.Value)
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				written = append(written, x.X)
			}
		}
	})

	for _, e := range written {
		id, ok := e.(*ast.Ident)
		if ok {
			delete(fresh, g.info.Uses[id])
		}
	}

	return fresh
}

// isCall reports whether e calls the function.
func (n *narrowing) isCall(g *checkedGroup, e ast.Expr) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}

	var id *ast.Ident

	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	default:
		return false
	}

	fn, ok := g.info.Uses[id].(*gotypes.Func)

	return ok && fn.FullName() == n.fn.FullName()
}

// refuseAt refuses the original site of p, a position in a changed file.
func (n *narrowing) refuseAt(p token.Position, origin origins, reason string) {
	r := siteRefusal{file: p.Filename, line: p.Line, reason: reason}

	file, _, err := n.ws.FindFile(p.Filename)
	offset := origin.start(p)

	if err == nil && offset >= 0 {
		r.line = 1 + strings.Count(string(file.OriginalContent[:offset]), "\n")
	}

	n.addRefusal(r)
}

func (n *narrowing) addRefusal(r siteRefusal) {
	if !slices.Contains(n.op.refusals, r) {
		n.op.refusals = append(n.op.refusals, r)
	}
}

// uncheckedSite reports a group that did not type-check before the change.
func (n *narrowing) uncheckedSite(g checkedGroup) pkgtypes.SkippedSite {
	site := pkgtypes.SkippedSite{Reason: "type error before the change, so assertions near it may be left: " + g.errs[0].Error()}

	terr, ok := errors.AsType[gotypes.Error](g.errs[0])
	if ok {
		p := terr.Fset.Position(terr.Pos)
		site.File, site.Line = p.Filename, p.Line
	}

	return site
}
