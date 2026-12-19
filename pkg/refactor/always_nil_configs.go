package refactor

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"log/slog"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// AlwaysNilErrorsRequest selects what AlwaysNilErrorsAcrossConfigs reports.
type AlwaysNilErrorsRequest struct {
	// Packages keeps the declarations whose package is one of these import
	// paths or directories; empty keeps every package. Calls count regardless.
	Packages []string
}

// AlwaysNilErrorFinding is a function whose last error result is nil on every
// return, and whether change_signature remove_return accepts removing it.
type AlwaysNilErrorFinding struct {
	Function  string
	Signature string
	File      string
	Line      int
	Column    int
	// Configs names the configurations that declare it; empty when all do.
	Configs   []string
	CallSites int
	Fixable   bool
	// Propagate is set when remove_return needs propagate: the function
	// satisfies workspace interfaces, and every method they change returns nil,
	// or a function that returns its call whole loses the result too.
	Propagate bool
	// Reason says what stops remove_return when Fixable is false.
	Reason string
}

// AlwaysNilErrorsReport is the outcome of AlwaysNilErrorsAcrossConfigs.
type AlwaysNilErrorsReport struct {
	DetectHeader
	Findings []AlwaysNilErrorFinding
}

// AlwaysNilErrorsAcrossConfigs finds the functions whose last result is error
// and that return nil on every return under each build configuration declaring
// them, and judges them with the checks change_signature remove_return makes.
func (e *DefaultEngine) AlwaysNilErrorsAcrossConfigs(req AlwaysNilErrorsRequest) (*AlwaysNilErrorsReport, error) {
	run := &alwaysNilRun{
		detectRun:  newDetectRun(req.Packages),
		decls:      make(map[declSite]*alwaysNilDecl),
		declaredIn: make(map[declSite][]string),
		declViews:  make(map[declKey]int),
		nilViews:   make(map[declKey]int),
		plans:      make(map[declKey][]string),
		methods:    make(map[string][]methodDecl),
		closures:   make(map[string][][]types.SymbolKey),
		calls:      make(map[declKey]map[token.Pos]bool),
		logger:     e.logger,
	}

	views, err := e.visitAlwaysNil(run)
	if err != nil {
		return nil, err
	}

	run.refuseSharedMethods(views)
	run.confirmAcrossConfigs(e, views)

	return run.report(views), nil
}

// visitAlwaysNil gathers what run needs from every view, judging each
// finding in the view it is found in.
func (e *DefaultEngine) visitAlwaysNil(run *alwaysNilRun) ([]*analysis.View, error) {
	views, err := e.beginRun(run)
	if err != nil {
		return nil, fmt.Errorf("always nil errors across configs: %w", err)
	}
	defer e.endRun(run)

	err = run.requirePackage(views)
	if err != nil {
		return nil, fmt.Errorf("always nil errors across configs: %w", err)
	}

	for _, v := range views {
		err := run.visit(v)
		if err != nil {
			return nil, viewError(views, v, err)
		}
	}

	run.head = run.header(views)

	return views, nil
}

// confirmAcrossConfigs plans each finding that looks fixable the way
// change_signature does, under every configuration, which sees what the
// views' own judgements cannot: declarations in other configurations that
// change with it. A refusal replaces the finding's verdict.
func (r *alwaysNilRun) confirmAcrossConfigs(e *DefaultEngine, views []*analysis.View) {
	if len(views) < 2 {
		return
	}

	for _, d := range r.decls {
		if d.Reason != "" && !d.sites || r.nilViews[d.key] != r.declViews[d.key] || r.signatureRefusal(d.key, d.Function, d.File, d.shape) != "" || r.viewsAgree(d.key, len(views)) {
			continue
		}

		d.Reason = ""

		req := ChangeSignatureRequest{
			FunctionName: d.key.displayName(), SourceFile: d.File, Subcommand: "remove_return",
			NewReturns: d.keep, PropagateToInterface: d.Propagate,
		}

		plan, needsPropagate, err := e.changeSignatureAcrossConfigs(req)
		if err != nil && needsPropagate && !d.Propagate {
			// Another configuration's function returns this one's call whole.
			d.Propagate, req.PropagateToInterface = true, true
			plan, _, err = e.changeSignatureAcrossConfigs(req)
		}

		if err == nil {
			err = GeneratedFileEdits(plan.Changes)
		}

		if err == nil {
			d.Reason = typeErrorsOf(plan)
		} else {
			d.Reason = err.Error()
		}
	}
}

// viewsAgree reports whether every one of the n views declares key and made
// the same plan for it: nothing a view lacks, a declaration, a forwarder or a
// caller, can change what the views' own judgements found.
func (r *alwaysNilRun) viewsAgree(key declKey, n int) bool {
	plans := r.plans[key]

	return r.declViews[key] == n && len(plans) == n && !slices.ContainsFunc(plans, func(p string) bool { return p != plans[0] })
}

// methodDecl is a method with a body, as one view declares it.
type methodDecl struct {
	key    declKey
	fn     *gotypes.Func
	survey *ifaceSurvey
}

// refuseSharedMethods marks the findings of methods that change together with a
// method returning an error, which a view that lacks that method cannot see. It
// joins the interface closures of every view, then judges each group as one view
// judges its members.
func (r *alwaysNilRun) refuseSharedMethods(views []*analysis.View) {
	if len(views) < 2 {
		return
	}

	for _, d := range r.decls {
		if d.Reason != "" || d.key.Recv == "" {
			continue
		}

		group := r.sharedGroup(d.key)
		for _, m := range r.methods[d.key.Name] {
			if r.nilViews[m.key] != r.declViews[m.key] && group[m.key.SymbolKey] {
				d.Reason = fmt.Sprintf("%s does not always return nil, so propagate would drop its error result", funcLabel(m.fn))
				break
			}
		}
	}
}

// sharedGroup returns the methods that change with key under any view: the
// closure of each declaration of the name, joined where two share a member.
func (r *alwaysNilRun) sharedGroup(key declKey) map[types.SymbolKey]bool {
	closures := r.closures[key.Name]
	if closures == nil {
		closures = r.methodClosures(key.Name)
		r.closures[key.Name] = closures
	}

	group := map[types.SymbolKey]bool{key.SymbolKey: true}

	for grew := true; grew; {
		grew = false

		for _, keys := range closures {
			if !slices.ContainsFunc(keys, func(k types.SymbolKey) bool { return group[k] }) {
				continue
			}

			for _, k := range keys {
				grew = grew || !group[k]
				group[k] = true
			}
		}
	}

	return group
}

// methodClosures returns, for each method of the name that a view declares, the
// keys of the methods that change with it in that view, itself included.
func (r *alwaysNilRun) methodClosures(name string) [][]types.SymbolKey {
	closures := make([][]types.SymbolKey, 0, len(r.methods[name]))

	for _, m := range r.methods[name] {
		members, err := propagatedMembers(m.survey, m.fn, func(f *gotypes.Func, ext ifaceCandidate) error {
			return externalInterfaceError("change", f, ext)
		})
		if err != nil {
			continue
		}

		keys := []types.SymbolKey{m.key.SymbolKey}

		for _, f := range members {
			k, ok := types.SymbolKeyOf(f)
			if ok {
				keys = append(keys, k)
			}
		}

		closures = append(closures, keys)
	}

	return closures
}

// typeErrorsOf returns why plan, which change_signature made, cannot be
// applied: the type errors it introduces or that it is unverified.
func typeErrorsOf(plan *types.RefactoringPlan) string {
	if plan.Impact != nil {
		for _, issue := range plan.Impact.PotentialIssues {
			if issue.Severity == types.Error {
				return issue.Description
			}
		}
	}

	for _, s := range plan.SkippedSites {
		if s.File == "" {
			return s.Reason
		}
	}

	return ""
}

// alwaysNilDecl is a declaration that returns nil in some view.
type alwaysNilDecl struct {
	AlwaysNilErrorFinding
	key   declKey
	shape string
	keep  []string // the result types left when the last is removed
	// sites is set when the reason is sites a view could not rewrite, which
	// the declarations of another view may remove.
	sites bool
}

// alwaysNilRun gathers the always-nil declarations and the calls of each view.
type alwaysNilRun struct {
	detectRun
	decls map[declSite]*alwaysNilDecl
	// declaredIn names the configurations declaring each site.
	declaredIn map[declSite][]string
	// declViews and nilViews count the views declaring a function and those in
	// which every return of it is nil.
	declViews map[declKey]int
	nilViews  map[declKey]int
	// plans holds the fingerprint of the plan each view made for a function it
	// accepted.
	plans map[declKey][]string
	// methods holds, by name, each method with a body that any view declares.
	methods map[string][]methodDecl
	// closures caches methodClosures by method name.
	closures map[string][][]types.SymbolKey
	// calls is keyed by Lparen, which every link of a method chain shares.
	calls map[declKey]map[token.Pos]bool
	// head is taken before endRun releases the views: afterwards the packages
	// they planned in no longer count as type-checked.
	head   DetectHeader
	logger *slog.Logger
}

func (r *alwaysNilRun) visit(v *analysis.View) error {
	idx := r.indexOf(v)
	if !idx.HasTypeInfo() {
		return fmt.Errorf("no package has type information")
	}

	ws := v.Workspace
	decls := buildFuncDeclIndex(ws)
	survey := surveyInterfaces(ws)

	for fn, decl := range decls {
		if decl.Decl == nil || decl.Decl.Body == nil {
			continue
		}

		symbol, ok := types.SymbolKeyOf(fn)
		if !ok {
			continue
		}

		key := declKey{symbol, fn.Pkg().Name()}

		if fn.Signature().Recv() != nil {
			r.methods[fn.Name()] = append(r.methods[fn.Name()], methodDecl{key, fn, survey})
		}

		nilHere := alwaysNilError(decl.Pkg.TypesInfo, fn, decl.Decl)

		r.declViews[key]++
		if nilHere {
			r.nilViews[key]++
		}

		if decl.File.Generated || !r.wanted(decl.Pkg) {
			continue
		}

		site := declSite{File: decl.File.Path, Pos: fn.Pos()}
		r.declaredIn[site] = append(r.declaredIn[site], v.Config.String())
		r.recordSignature(key, declShape(decl))

		if !nilHere {
			continue
		}

		j := r.judge(v, idx, decls, survey, fn, key, decl)

		if j.fingerprint != "" {
			r.plans[key] = append(r.plans[key], j.fingerprint)
		}

		r.add(v, fn, decl, key, j)

		if r.calls[key] == nil {
			r.calls[key] = make(map[token.Pos]bool)
		}

		for _, call := range idx.CallSitesOf(fn) {
			r.calls[key][call.Call.Lparen] = true
		}
	}

	r.collectTypeErrors(v)
	r.planned(v, nil)

	return nil
}

// nilJudgement is how remove_return judges fn in one view: why it refuses, or
// that it accepts, with propagate when the interfaces fn satisfies must change too.
type nilJudgement struct {
	reason    string
	propagate bool
	// fingerprint identifies the plan that was accepted, or the sites that were
	// refused when sites is set.
	fingerprint string
	// sites is set when the refusal is of sites that another configuration's
	// declarations can remove.
	sites bool
}

// fingerprintOf identifies the changes of plan, whatever their order.
func fingerprintOf(plan *types.RefactoringPlan) string {
	ids := make([]string, len(plan.Changes))
	for i, c := range plan.Changes {
		ids[i] = fmt.Sprintf("%#v", identityOf(c))
	}

	slices.Sort(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, "\n")))

	return string(sum[:])
}

// refusalFingerprint identifies refusals, whatever their order.
func refusalFingerprint(refusals []siteRefusal) string {
	ids := make([]string, len(refusals))
	for i, r := range refusals {
		ids[i] = r.String()
	}

	slices.Sort(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, "\n")))

	return string(sum[:])
}

// judge runs the remove_return operation that changes fn, the way change_signature
// does in a view, and the checks it runs on the finished plan.
func (r *alwaysNilRun) judge(v *analysis.View, idx *analysis.ReferenceIndex, decls map[*gotypes.Func]*funcDecl, survey *ifaceSurvey, fn *gotypes.Func, key declKey, decl *funcDecl) nilJudgement {
	var members []*gotypes.Func

	if fn.Signature().Recv() != nil {
		var err error

		members, err = propagatedMembers(survey, fn, func(f *gotypes.Func, ext ifaceCandidate) error {
			return externalInterfaceError("change", f, ext)
		})
		if err != nil {
			return nilJudgement{reason: err.Error()}
		}

		for _, m := range members {
			why := propagatedRefusal(decls, m)
			if why != "" {
				return nilJudgement{reason: why}
			}
		}
	}

	// The results left after removal, as the declaration writes them.
	returns := signatureOf(decl.Decl.Type).returns
	ws := v.Workspace
	propagate := len(members) > 0

	newOp := func() *ChangeSignatureOperation {
		return ChangeSignatureRequest{
			FunctionName: key.displayName(), SourceFile: decl.File.Path, Subcommand: "remove_return",
			NewReturns: returns[:len(returns)-1], PropagateToInterface: propagate, CachedIndex: idx,
		}.operation(r.logger)
	}

	op := newOp()

	err := op.Validate(ws)
	if err != nil {
		return nilJudgement{reason: err.Error()}
	}

	plan, err := op.Execute(ws)
	if err != nil && op.forwardRefused && !propagate {
		// A function that returns fn's call whole has to lose the result too.
		propagate = true
		op = newOp()
		plan, err = op.Execute(ws)
	}

	if err != nil {
		if len(op.refusals) > 0 {
			return nilJudgement{reason: slices.MinFunc(op.refusals, compareRefusals).String(), sites: true, fingerprint: refusalFingerprint(op.refusals)}
		}

		return nilJudgement{reason: err.Error()}
	}

	err = GeneratedFileEdits(plan.Changes)
	if err != nil {
		return nilJudgement{reason: err.Error()}
	}

	check := verifyWithoutUnused(v, plan)
	if len(check.NewErrors) > 0 {
		return nilJudgement{reason: "the change would introduce type errors: " + check.NewErrors[0]}
	}

	if check.Skipped != "" {
		return nilJudgement{reason: "the change could not be type-checked and is unverified: " + check.Skipped}
	}

	return nilJudgement{propagate: propagate, fingerprint: fingerprintOf(plan)}
}

// propagatedRefusal returns why propagate cannot change the method m, which fn
// satisfies, or "": its error result must be nil on every return too.
func propagatedRefusal(decls map[*gotypes.Func]*funcDecl, m *gotypes.Func) string {
	d := decls[canonicalFunc(m)]
	if d == nil {
		return fmt.Sprintf("it changes with %s, whose declaration is not in the workspace", funcLabel(m))
	}

	if d.Decl == nil || alwaysNilError(d.Pkg.TypesInfo, m, d.Decl) {
		return "" // an interface method has no body
	}

	return fmt.Sprintf("%s does not always return nil, so propagate would drop its error result", funcLabel(m))
}

// add records fn as always nil in one view. The first reason any view gives is kept.
func (r *alwaysNilRun) add(v *analysis.View, fn *gotypes.Func, decl *funcDecl, key declKey, j nilJudgement) {
	site := declSite{File: decl.File.Path, Pos: fn.Pos()}

	d := r.decls[site]
	if d == nil {
		pos := v.Workspace.FileSet.Position(fn.Pos())
		returns := signatureOf(decl.Decl.Type).returns
		d = &alwaysNilDecl{key: key, shape: declShape(decl), keep: returns[:len(returns)-1]}
		d.Function, d.Signature = key.displayName(), funcSignature(fn)
		d.File, d.Line, d.Column = decl.File.Path, pos.Line, pos.Column
		r.decls[site] = d
	}

	if d.Reason == "" && j.reason != "" {
		d.Reason, d.sites = j.reason, j.sites
	}

	d.Propagate = d.Propagate || j.propagate
}

func (r *alwaysNilRun) report(views []*analysis.View) *AlwaysNilErrorsReport {
	out := &AlwaysNilErrorsReport{DetectHeader: r.head}
	for site, d := range r.decls {
		if r.nilViews[d.key] != r.declViews[d.key] {
			continue // some configuration returns a non-nil error
		}

		f := d.AlwaysNilErrorFinding

		declaring := r.declaredIn[site]
		if len(declaring) != len(views) {
			f.Configs = declaring
		}

		f.CallSites = len(r.calls[d.key])

		f.Reason = d.Reason
		if f.Reason == "" {
			f.Reason = r.signatureRefusal(d.key, d.Function, d.File, d.shape)
		}

		f.Fixable = f.Reason == ""
		f.Propagate = f.Fixable && d.Propagate
		out.Findings = append(out.Findings, f)
	}

	slices.SortFunc(out.Findings, func(a, b AlwaysNilErrorFinding) int {
		return cmp.Or(strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
	})

	return out
}

var errorType = gotypes.Universe.Lookup("error").Type()

// alwaysNilError reports whether the last result of fn is error and every
// return of decl's body, outside func literals, returns the predeclared nil in
// that position. A function with no return statement does not qualify, and
// neither does a bare return or one that forwards another call's results.
func alwaysNilError(info *gotypes.Info, fn *gotypes.Func, decl *ast.FuncDecl) bool {
	results := fn.Signature().Results()

	n := results.Len()
	if n == 0 || !gotypes.Identical(results.At(n-1).Type(), errorType) || mentionsNamedError(info, decl) {
		return false
	}

	returns, nilOnly := 0, true

	walkBodyForReturnStmts(decl.Body, func(ret *ast.ReturnStmt) {
		returns++
		nilOnly = nilOnly && len(ret.Results) == n && isUniverseNil(info, ret.Results[n-1])
	})

	return returns > 0 && nilOnly
}

// mentionsNamedError reports whether the body of decl, closures included,
// mentions its last result when that result is named: a write or read of it
// can make the returned error non-nil.
func mentionsNamedError(info *gotypes.Info, decl *ast.FuncDecl) bool {
	fields := listOf(decl.Type.Results)
	if len(fields) == 0 || len(fields[len(fields)-1].Names) == 0 {
		return false
	}

	names := fields[len(fields)-1].Names

	name := names[len(names)-1]
	if name.Name == "_" {
		return false
	}

	obj := info.Defs[name]
	mentioned := false

	ast.Inspect(decl.Body, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if ok && info.Uses[id] == obj {
			mentioned = true
		}

		return !mentioned
	})

	return mentioned
}

// isUniverseNil reports whether e is the predeclared nil, not a shadowing identifier.
func isUniverseNil(info *gotypes.Info, e ast.Expr) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return false
	}

	_, isNil := info.Uses[id].(*gotypes.Nil)

	return isNil
}
