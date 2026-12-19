package refactor

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	gotypes "go/types"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// changeSignaturePlanner plans change_signature in one view.
type changeSignaturePlanner struct {
	viewIndexes
	planTypeChecks
	engine *DefaultEngine
	req    ChangeSignatureRequest
	// before holds the signature of each altered declaration as first seen; a
	// linked declaration must match it to receive the same change.
	before map[types.SymbolKey]declSignature
	// forwarded holds the declarations changed because they forward a removed
	// result; under another build configuration they must lose no error either.
	// named holds those changed as requested, which keep the rules of the request.
	forwarded, named types.SymbolKeySet
	// removedIdx is the index of the removed result of the requested function.
	removedIdx int
	// needsPropagate is set when a view refused because a function that returns
	// a call whole would have to lose the result too.
	needsPropagate bool
}

// planTypeChecks holds the latest type check of each view's plan, in planning
// order.
type planTypeChecks struct{ checks []viewTypeCheck }

// viewTypeCheck is the type check of one view's plan.
type viewTypeCheck struct {
	view   *analysis.View
	result *TypeCheckResult
}

// declSignature is a declaration's parameters and result types, as text.
type declSignature struct {
	params  []Parameter
	returns []string
}

func (s declSignature) String() string {
	params := make([]string, len(s.params))
	for i, p := range s.params {
		params[i] = strings.TrimSpace(p.Name + " " + p.Type)
	}

	out := "(" + strings.Join(params, ", ") + ")"
	if len(s.returns) > 0 {
		out += " (" + strings.Join(s.returns, ", ") + ")"
	}

	return out
}

func (s declSignature) equal(o declSignature) bool {
	return paramsEqual(s.params, o.params) && slices.Equal(s.returns, o.returns)
}

func paramsEqual(a, b []Parameter) bool {
	return slices.EqualFunc(a, b, paramEqual)
}

func paramEqual(x, y Parameter) bool {
	return x.Name == y.Name && normalizeType(x.Type) == normalizeType(y.Type)
}

// normalizeType prints a Go type expression canonically; text that does not
// parse is returned unchanged.
func normalizeType(text string) string {
	expr, err := parser.ParseExpr(text)
	if err != nil {
		return text
	}

	return gotypes.ExprString(expr)
}

// signatureOf returns ft's parameters and results, one entry per name.
func signatureOf(ft *ast.FuncType) declSignature {
	var s declSignature

	for _, f := range listOf(ft.Params) {
		typ := gotypes.ExprString(f.Type)
		if len(f.Names) == 0 {
			s.params = append(s.params, Parameter{Type: typ})
		}

		for _, n := range f.Names {
			s.params = append(s.params, Parameter{Name: n.Name, Type: typ})
		}
	}

	for _, f := range listOf(ft.Results) {
		typ := gotypes.ExprString(f.Type)
		for range max(len(f.Names), 1) {
			s.returns = append(s.returns, typ)
		}
	}

	return s
}

func listOf(fl *ast.FieldList) []*ast.Field {
	if fl == nil {
		return nil
	}

	return fl.List
}

func (p *changeSignaturePlanner) planIn(v *analysis.View, linked types.SymbolKeySet) (configResult, error) {
	return planSignatureView(&p.viewIndexes, p, v, linked)
}

// verify type-checks plan in v and keeps the result for reportTypeChecks, after
// adding to plan the removal of what its changes leave unused. It checks only
// the packages the plan touches and those in also, under v's build configuration.
func (p *planTypeChecks) verify(v *analysis.View, plan *types.RefactoringPlan, also ...*types.Package) *TypeCheckResult {
	check := viewTypeCheck{view: v, result: verifyWithoutUnused(v, plan, also...)}

	i := slices.IndexFunc(p.checks, func(c viewTypeCheck) bool { return c.view == v })
	if i < 0 {
		p.checks = append(p.checks, check)
	} else {
		p.checks[i] = check
	}

	return check.result
}

// reportTypeChecks marks plan blocked by the type errors it would introduce.
// Errors in files the plan already reports as left unedited are not counted,
// and a check that could not run is listed in skipped_sites: the plan is unverified.
func (p *planTypeChecks) reportTypeChecks(plan *types.RefactoringPlan) {
	var unedited []string
	for _, u := range plan.Coverage.Uncovered {
		unedited = append(unedited, u.Path+":")
	}

	for _, s := range plan.SkippedSites {
		unedited = append(unedited, s.File+":")
	}
	var newErrors []string

	for _, c := range p.checks {
		for _, e := range c.result.NewErrors {
			if slices.ContainsFunc(unedited, func(prefix string) bool { return strings.HasPrefix(e, prefix) }) {
				continue
			}

			if len(p.checks) > 1 {
				e = fmt.Sprintf("[%s] %s", c.view.Config, e)
			}

			newErrors = append(newErrors, e)
		}

		if c.result.Skipped == "" {
			continue
		}
		// PlanResult has no field for an unverified plan; a site without a file is the closest.
		plan.SkippedSites = append(plan.SkippedSites, types.SkippedSite{
			Reason: "the plan could not be type-checked and is unverified: " + c.result.Skipped,
		})
	}

	if len(newErrors) == 0 {
		return
	}

	if plan.Impact == nil {
		plan.Impact = &types.ImpactAnalysis{}
	}

	plan.Impact.PotentialIssues = append(plan.Impact.PotentialIssues, types.Issue{
		Type:        types.IssueTypeMismatch,
		Severity:    types.Error,
		Description: "the change would introduce type errors:\n" + strings.Join(newErrors, "\n"),
	})
}

// requestedIn validates the request in ws. A function ws does not declare is a
// SymbolNotFound error.
func (p *changeSignaturePlanner) requestedIn(ws *types.Workspace) (*funcTarget, error) {
	op := p.operation(p.req.FunctionName, p.req.SourceFile)

	err := op.Validate(ws)
	if err != nil {
		return nil, fmt.Errorf("change signature operation validation failed: %w", err)
	}

	return &funcTarget{name: op.FunctionName, file: op.SourceFile}, nil
}

func (p *changeSignaturePlanner) operation(name, file string) *ChangeSignatureOperation {
	req := p.req
	req.FunctionName, req.SourceFile = name, file

	return req.operation(p.engine.logger)
}

// run changes t to the requested signature. A linked declaration that already
// has it is left alone, and one whose signature differs from that of the
// declaration the change was planned against aborts the run. A removed result
// changes every declaration of the view that changes under any configuration
// in one operation, so that each plan knows all of them.
func (p *changeSignaturePlanner) run(r *signatureRun, t funcTarget, requested bool) error {
	ws := r.view.Workspace

	var peers []signaturePeer

	if p.req.Subcommand == "remove_return" {
		var err error

		t, peers, err = p.group(r, t, requested)
		if err != nil || t.name == "" {
			return err
		}
	} else if !requested {
		skip, err := p.checkLinked(t)
		if skip || err != nil {
			return err
		}
	}

	op := p.operation(t.name, t.file)
	op.peers = peers

	if !requested {
		err := op.Validate(ws)
		if err != nil {
			return fmt.Errorf("change signature operation validation failed: %w", err)
		}

		if p.forwarded.Has(t.key) && !p.named.Has(t.key) {
			op.forwardedSeed, op.RemovedReturnIndex = true, p.removedIdx
		}
	}

	op.namedElsewhere, op.forwardedElsewhere = p.named, p.forwarded

	op.Importer = r.view.Parser.Importer()

	altered, err := r.execute(op)
	p.needsPropagate = p.needsPropagate || op.forwardRefused

	if err != nil {
		err = fmt.Errorf("failed to generate change signature plan: %w", err)

		var refusals *refusalsError
		if !errors.As(err, &refusals) || p.req.Subcommand != "remove_return" {
			return err
		}

		// Another configuration may yet link a declaration that this view's
		// refused sites need; its last plan decides.
		r.refused = cmp.Or(r.refused, err)
	}

	if p.forwarded == nil {
		p.forwarded, p.named = make(types.SymbolKeySet), make(types.SymbolKeySet)
	}

	for _, k := range op.forwardedKeys {
		p.forwarded[k] = struct{}{}
	}

	p.named.AddAll(op.named)

	if requested {
		p.removedIdx = op.RemovedReturnIndex
	}

	if p.before == nil {
		p.before = make(map[types.SymbolKey]declSignature)
	}

	for _, d := range altered {
		_, seen := p.before[d.Key]

		decl, ok := r.decls[d.Key]
		if ok && !seen {
			p.before[d.Key] = signatureOf(decl.ft)
		}
	}

	return nil
}

// checkLinked reports whether t already has the requested signature, and fails
// when it differs from the signature the change was planned against.
func (p *changeSignaturePlanner) checkLinked(t funcTarget) (skip bool, err error) {
	cur := signatureOf(t.ft)

	want, ok := p.before[t.key]
	if !ok || cur.equal(want) {
		return false, nil
	}

	if p.satisfiedBy(cur) {
		return true, nil
	}

	return false, fmt.Errorf(
		"%s in %s has signature %s, which differs from %s, the signature it is changed from under another build configuration; make the declarations agree first",
		qualifiedName(t.key), t.file, cur, want)
}

// satisfiedBy reports whether cur already has what the request asks for.
func (p *changeSignaturePlanner) satisfiedBy(cur declSignature) bool {
	changesParams := len(p.req.NewParams) > 0 || strings.HasSuffix(p.req.Subcommand, "_param")

	changesReturns := len(p.req.NewReturns) > 0 || strings.HasSuffix(p.req.Subcommand, "_return")
	if changesParams && !paramsEqual(cur.params, p.req.NewParams) {
		return false
	}

	if changesReturns {
		want := make([]string, len(p.req.NewReturns))
		for i, ret := range p.req.NewReturns {
			want[i] = normalizeType(ret)
		}

		return slices.Equal(cur.returns, want)
	}

	return true
}

// group returns the declaration that the operation of a removed result
// starts from, and the other linked declarations of the view that change in it,
// both without those that already have the new signature. The requested
// function starts it; otherwise a declaration changed as requested does, so the
// outcome does not depend on the order of keys. An empty name means nothing is left to change.
func (p *changeSignaturePlanner) group(r *signatureRun, t funcTarget, requested bool) (funcTarget, []signaturePeer, error) {
	var pending []funcTarget

	if !requested {
		pending = append(pending, t)
	}

	for _, o := range r.linked {
		if !r.covered.Has(o.key) && (o.name != t.name || o.file != t.file) {
			pending = append(pending, o)
		}
	}

	var todo []funcTarget

	for _, o := range pending {
		skip, err := p.checkLinked(o)
		if err != nil {
			return funcTarget{}, nil, err
		}

		if !skip {
			todo = append(todo, o)
		}
	}

	if requested {
		todo = append([]funcTarget{t}, todo...)
	}

	if len(todo) == 0 {
		return funcTarget{}, nil, nil
	}

	if !requested {
		first := max(slices.IndexFunc(todo, func(o funcTarget) bool { return p.named.Has(o.key) }), 0)
		todo[0], todo[first] = todo[first], todo[0]
	}

	peers := make([]signaturePeer, len(todo)-1)
	for i, o := range todo[1:] {
		peers[i] = signaturePeer{fn: o.fn, named: p.named.Has(o.key)}
	}

	return todo[0], peers, nil
}

// complete imports the packages of the new parameter and return types in each
// altered declaration's file.
func (p *changeSignaturePlanner) complete(r *signatureRun) {
	var typeTexts []string
	for _, param := range p.req.NewParams {
		typeTexts = append(typeTexts, param.Type)
	}

	typeTexts = append(typeTexts, p.req.NewReturns...)
	var paths []string

	for _, q := range typeQualifiers(typeTexts) {
		ipath := importPathFor(r.view.Workspace, q, p.req.SourceFile)
		if ipath != "" && !slices.Contains(paths, ipath) {
			paths = append(paths, ipath)
		}
	}

	r.addImports(paths)
}

// typeQualifiers returns the package qualifiers the type expressions use, sorted.
func typeQualifiers(typeTexts []string) []string {
	var c qualifierCollector

	for _, text := range typeTexts {
		expr, err := parser.ParseExpr(text)
		if err == nil {
			ast.Inspect(expr, c.visit)
		}
	}

	slices.Sort(c.names)

	return c.names
}

type qualifierCollector struct{ names []string }

func (c *qualifierCollector) visit(n ast.Node) bool {
	sel, ok := n.(*ast.SelectorExpr)
	if ok {
		id, ok := sel.X.(*ast.Ident)
		if ok && !slices.Contains(c.names, id.Name) {
			c.names = append(c.names, id.Name)
		}
	}

	return true
}

// importPathFor returns the import path qualifier names in ws: the one
// preferFile imports it as, else the only one any file does, else the standard
// library package of that name. It is empty when the path is ambiguous or unknown.
func importPathFor(ws *types.Workspace, qualifier, preferFile string) string {
	found := make(map[string]bool)
	preferred := ""

	for _, pkg := range ws.Packages {
		for _, f := range allFilesOf(pkg) {
			if f.AST == nil {
				continue
			}

			for _, imp := range f.AST.Imports {
				ipath, err := strconv.Unquote(imp.Path.Value)
				if err != nil || importedAs(imp, ipath) != qualifier {
					continue
				}

				found[ipath] = true
				if f.Path == preferFile {
					preferred = ipath
				}
			}
		}
	}

	if preferred != "" {
		return preferred
	}

	for ipath := range found {
		if len(found) == 1 {
			return ipath
		}
	}

	if len(found) == 0 {
		pkg, err := build.Default.Import(qualifier, "", build.FindOnly)
		if err == nil && pkg.Goroot {
			return qualifier
		}
	}

	return ""
}

var majorVersionElem = regexp.MustCompile(`^v[0-9]+$`)

// importedAs returns the name an import declaration binds in its file.
func importedAs(imp *ast.ImportSpec, ipath string) string {
	if imp.Name != nil {
		return imp.Name.Name
	}

	base := path.Base(ipath)
	if majorVersionElem.MatchString(base) && strings.Contains(ipath, "/") {
		base = path.Base(path.Dir(ipath))
	}

	return base
}
