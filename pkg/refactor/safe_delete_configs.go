package refactor

import (
	"cmp"
	"fmt"
	"go/token"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// maxListedBlockers bounds how many blockers a refusal spells out.
const maxListedBlockers = 10

// safeDeletePlanner plans safe_delete in one view. A view deletes the
// requested symbols and the declarations with a key deleted in another view,
// and reports the references to any of them from outside the deleted
// declarations as blockers.
type safeDeletePlanner struct {
	viewIndexes
	planTypeChecks
	reqs []types.SafeDeleteRequest
	// errPrefix wraps every error of the run when set.
	errPrefix string
	// stepNos numbers reqs in errors when set.
	stepNos []int
	// found[i] is set once some view resolves reqs[i]; lookupErrs[i] is the
	// first error that resolving it gave.
	found      []bool
	lookupErrs []error
	// propagating holds the keys of the methods whose closure goes with them,
	// under any configuration.
	propagating types.SymbolKeySet
	// typeSites holds the type errors of each view's latest plan.
	typeSites map[*analysis.View][]types.SkippedSite
	// typeLeft counts, by directory, the errors of a view left out of typeSites.
	typeLeft map[*analysis.View]map[string]int
	// refused holds the blockers the last refuse call was given.
	refused []types.Blocker
}

// requestedRoots holds the symbols a view is asked to delete. When there are
// none, notFound is the first error that resolving a request gave.
type requestedRoots struct {
	symbols  []*types.Symbol
	notFound error
}

func (p *safeDeletePlanner) operation(req types.SafeDeleteRequest, idx *analysis.ReferenceIndex) *SafeDeleteOperation {
	return &SafeDeleteOperation{
		SymbolName:  req.Symbol,
		SourceFile:  req.SourceFile,
		Line:        req.Line,
		Scope:       types.WorkspaceScope,
		Force:       req.Force,
		CachedIndex: idx,
	}
}

// rootsIn returns the symbols ws is asked to delete: those the requests and
// the linked keys name, with the methods that go with a request's method when
// it propagates. The error is a request that cannot propagate.
func (p *safeDeletePlanner) rootsIn(ws *types.Workspace, linked types.SymbolKeySet) (requestedRoots, error) {
	if p.found == nil {
		p.found = make([]bool, len(p.reqs))
		p.lookupErrs = make([]error, len(p.reqs))
	}

	var (
		roots    []*types.Symbol
		notFound error
	)

	for i, req := range p.reqs {
		_, _, _, symbol, err := p.operation(req, nil).resolveSourceAndSymbol(ws)
		if err != nil {
			err = p.stepError(i, err)
			if p.lookupErrs[i] == nil {
				p.lookupErrs[i] = err
			}

			if notFound == nil {
				notFound = err
			}

			continue
		}

		p.found[i] = true

		if !req.Propagate {
			roots = append(roots, symbol)
			continue
		}

		members, err := propagatedSymbols(ws, symbol)
		if err != nil {
			return requestedRoots{}, p.stepError(i, err)
		}

		roots = withMembers(roots, members)
		p.propagate(members)
	}

	requested := len(roots)

	roots = withLinkedSymbols(ws, roots, linked)
	for _, sym := range slices.Clone(roots[requested:]) {
		if !p.propagating.Has(symbolKeyOrZero(sym)) {
			continue
		}

		members, err := propagatedSymbols(ws, sym)
		if err != nil {
			return requestedRoots{}, err
		}

		roots = withMembers(roots, members)
		p.propagate(members)
	}

	return requestedRoots{roots, notFound}, nil
}

// propagate records that the closure of the methods goes with them.
func (p *safeDeletePlanner) propagate(members []*types.Symbol) {
	if p.propagating == nil {
		p.propagating = make(types.SymbolKeySet)
	}

	for _, m := range members {
		addSymbolKey(p.propagating, m)
	}
}

func symbolKeyOrZero(sym *types.Symbol) types.SymbolKey {
	key, _ := symbolKeyOf(sym)
	return key
}

// withMembers appends the members that symbols do not cover yet.
func withMembers(symbols, members []*types.Symbol) []*types.Symbol {
	have := keysOf(symbols)

	for _, m := range members {
		key, ok := symbolKeyOf(m)
		if ok && !have.Has(key) {
			symbols = append(symbols, m)
			have[key] = struct{}{}
		}
	}

	return symbols
}

func (p *safeDeletePlanner) stepError(i int, err error) error {
	if p.stepNos == nil {
		return err
	}

	return fmt.Errorf("step %d: %w", p.stepNos[i], err)
}

func (p *safeDeletePlanner) planIn(v *analysis.View, linked types.SymbolKeySet) (configResult, error) {
	ws := v.Workspace
	op := p.operation(p.reqs[0], p.indexOf(v))
	declared := declaredSymbolKeys(ws)

	roots, err := p.rootsIn(ws, linked)
	if err != nil {
		return configResult{}, p.wrap(err)
	}

	if len(roots.symbols) == 0 {
		p.planned(v, nil)
		return configResult{absent: p.wrap(roots.notFound), declared: declared}, nil
	}

	targets, err := op.targetsOf(ws, roots.symbols)
	if err != nil {
		return configResult{}, p.wrap(err)
	}

	hasInterfaceMethod := slices.ContainsFunc(targets, deletionTarget.isInterfaceMethod)
	hasField := slices.ContainsFunc(targets, func(t deletionTarget) bool { return t.field != nil })
	blocking := op.blockingAmong(ws, targets)

	keys, blocking := splitFieldKeys(v, outsideFiles(blocking, v.ExcludedTestFiles()))

	plan := op.removalPlan(ws, targets, blocking)
	plan.Operations = []types.Operation{op}

	implicit := append(implicitBlockers(v, targets, analysis.TemplateNames(ws)), fieldReads(ws, targets)...)

	if len(keys) > 0 {
		for _, f := range keys {
			plan.Changes = append(plan.Changes, f.removals()...)
			addAffected(plan, f.file.Path)
		}

		plan.Impact.AffectedFiles = plan.AffectedFiles
		plan.Impact.AffectedPackages = op.getAffectedPackages(ws, plan.AffectedFiles)
	}

	res := configResult{
		plan:     plan,
		changed:  make(types.SymbolKeySet),
		reach:    reachOf(plan, nil),
		declared: declared,
		blockers: make([]types.Blocker, len(blocking)),
	}
	for _, t := range targets {
		addSymbolKey(res.changed, t.symbol)
		res.reach.names = append(res.reach.names, t.symbol.Name)
	}

	for i, ref := range blocking {
		res.blockers[i] = types.Blocker{Reference: ref}
	}

	for _, b := range implicit {
		res.blockers = append(res.blockers, b)

		if op.Force && b.Implicit != "" {
			plan.SkippedSites = append(plan.SkippedSites, types.SkippedSite{
				File: b.File, Line: b.Line, Snippet: b.Context,
				Reason: fmt.Sprintf("%s was force-deleted; %s", op.SymbolName, b.Implicit),
			})
		}
	}

	if len(keys) > 0 || hasInterfaceMethod || hasField {
		p.recordTypeErrors(v, plan, p.verify(v, plan, packagesLosingMembers(ws, targets)...))
	}

	op.dropAnalysis()
	p.planned(v, plan)

	return res, nil
}

// implicitBlockers returns the uses of targets that no reference names, and what
// deleting them would stop doing: places a type-check left unresolved, run-time values equal to a constant, values
// that reach a method through an interface, an embedded file or a type
// assertion. unused judges interface methods by the same uses. templates is
// analysis.TemplateNames of the view's workspace.
func implicitBlockers(v *analysis.View, targets []deletionTarget, templates map[string]bool) []types.Blocker {
	ws := v.Workspace

	out := unresolvedUses(v, targets)
	out = append(out, runtimeValueUses(ws, targets)...)
	out = append(out, interfaceUses(ws, targets, templates)...)
	out = append(out, embeddedUses(ws, targets)...)
	out = append(out, initializerUses(v, targets)...)
	out = append(out, assemblyUses(ws, targets)...)

	return append(out, assertionUses(ws, targets)...)
}

// fieldReads returns, for each field among targets, a blocker at a place that
// may read it without naming it.
func fieldReads(ws *types.Workspace, targets []deletionTarget) []types.Blocker {
	isField := func(t deletionTarget) bool { return t.field != nil }
	if !slices.ContainsFunc(targets, isField) {
		return nil
	}

	var out []types.Blocker
	reads := analysis.ImplicitFieldReads(ws)

	for _, t := range targets {
		use, ok := reads[t.symbol.Position]
		if ok && isField(t) {
			out = append(out, implicitUseBlocker(ws, t.symbol, use))
		}
	}

	return out
}

// runtimeValueUses returns, for each constant among targets, a blocker at the
// first site outside targets where a run-time value may equal it.
func runtimeValueUses(ws *types.Workspace, targets []deletionTarget) []types.Blocker {
	isConstant := func(t deletionTarget) bool { return t.symbol.Kind == types.ConstantSymbol }
	if !slices.ContainsFunc(targets, isConstant) {
		return nil
	}

	var out []types.Blocker
	values := analysis.CollectRuntimeValues(ws)

	for _, t := range targets {
		for _, site := range values.Sites(t.symbol.Position) {
			b := implicitUseBlocker(ws, t.symbol, site)
			if !insideTargets(ws, targets, &b.Reference) {
				out = append(out, b)
				break
			}
		}
	}

	return out
}

// interfaceUses returns, for each method deleted without its type, a blocker at
// the first conversion outside targets to an interface that uses it.
func interfaceUses(ws *types.Workspace, targets []deletionTarget, templates map[string]bool) []types.Blocker {
	isMethod := func(t deletionTarget) bool { return t.symbol.Kind == types.MethodSymbol && t.symbol == t.root }
	if !slices.ContainsFunc(targets, isMethod) {
		return nil
	}

	var out []types.Blocker

	wanted := make(map[token.Pos]bool)
	for _, t := range targets {
		wanted[t.symbol.Position] = isMethod(t)
	}

	uses := analysis.InterfaceUses(ws, deletedNodes(targets), wanted, templates)

	for _, t := range targets {
		use, ok := uses[t.symbol.Position]
		if ok && isMethod(t) {
			out = append(out, implicitUseBlocker(ws, t.symbol, use))
		}
	}

	return out
}

// embeddedUses returns, for each exported symbol asked to be deleted whose file
// is embedded, a blocker at the go:embed directive.
func embeddedUses(ws *types.Workspace, targets []deletionTarget) []types.Blocker {
	var out []types.Blocker
	sources := analysis.EmbeddedSources(ws)

	for _, t := range targets {
		use, ok := sources[t.symbol.File]
		if !ok || !t.symbol.Exported || t.symbol != t.root {
			continue
		}

		b := implicitUseBlocker(ws, t.symbol, use)
		if !insideTargets(ws, targets, &b.Reference) {
			out = append(out, b)
		}
	}

	return out
}

func implicitUseBlocker(ws *types.Workspace, symbol *types.Symbol, site analysis.ImplicitUse) types.Blocker {
	at := ws.FileSet.Position(site.Pos)

	return types.Blocker{
		Symbol:   symbol,
		Position: site.Pos,
		File:     site.File.Path,
		Offset:   at.Offset,
		Line:     at.Line,
		Column:   at.Column,
		Context:  lineAt(site.File.OriginalContent, at.Offset),
		Implicit: site.Reason,
	}
}

// unresolvedUses returns a blocker for each identifier outside targets that
// the type-check of v left unresolved in a file with a type error and that
// could name a target: inside an erroring expression a use has no type.
func unresolvedUses(v *analysis.View, targets []deletionTarget) []types.Blocker {
	ws := v.Workspace

	names := make(map[string]bool, len(targets))
	for _, t := range targets {
		names[t.symbol.Name] = true
	}
	var out []types.Blocker

	reach := analysis.NewImportReach(v)

	for _, m := range unresolvedMentions(v, names) {
		if insideTargets(ws, targets, &m.Reference) {
			continue
		}

		used := usedTarget(reach, m, targets)
		if used == nil {
			continue
		}

		b := m.blocker()
		b.Symbol = used.symbol
		out = append(out, b)
	}

	return out
}

// usedTarget returns the target of m's name that m could be a use of, or nil.
func usedTarget(reach *analysis.ImportReach, m unresolvedMention, targets []deletionTarget) *deletionTarget {
	for i, t := range targets {
		key, ok := symbolKeyOf(t.symbol)
		if !ok || t.symbol.Name != m.name {
			continue
		}

		if mayUse(reach, filepath.Dir(m.File), m.file.AST, key, filepath.Dir(t.file.Path)) {
			return &targets[i]
		}
	}

	return nil
}

// refuse stops an unforced delete that has blockers in any view.
func (p *safeDeletePlanner) refuse(blockers []types.Blocker) error {
	p.refused = blockers

	if p.reqs[0].Force || len(blockers) == 0 {
		return nil
	}

	err := p.operation(p.reqs[0], nil).refusal(len(blockers))
	err.Message += blockerNotes(blockers)

	return p.wrap(err)
}

func (p *safeDeletePlanner) wrap(err error) error {
	if p.errPrefix == "" {
		return err
	}

	return fmt.Errorf("%s: %w", p.errPrefix, err)
}

// blockerNotes lists the blockers, one per line: the references first, then
// what only some configurations see, could not be type-checked or is an
// implicit use.
func blockerNotes(blockers []types.Blocker) string {
	implicit := func(b types.Blocker) int {
		if b.Implicit != "" {
			return 1
		}

		return 0
	}
	ordered := slices.SortedStableFunc(slices.Values(blockers), func(a, b types.Blocker) int {
		return cmp.Compare(implicit(a), implicit(b))
	})

	var b strings.Builder

	for i, blocker := range ordered {
		if i == maxListedBlockers {
			fmt.Fprintf(&b, "\n  …and %d more", len(ordered)-maxListedBlockers)
			break
		}

		fmt.Fprintf(&b, "\n  %s:%d%s", blocker.File, blocker.Line, blocker.Note())
	}

	return b.String()
}

// outsideFiles returns the references that are not in the given files. A
// reference found by name in a test file the view could not type-check is left
// to the views that check the file, or to the scan of unchecked files.
func outsideFiles(refs []types.Reference, skip map[string]bool) []types.Reference {
	if len(skip) == 0 {
		return refs
	}

	kept := make([]types.Reference, 0, len(refs))
	for _, ref := range refs {
		if !skip[ref.File] {
			kept = append(kept, ref)
		}
	}

	return kept
}

// safeDeleteBatchPlanner plans the safe_delete steps of a batch together: a
// use inside code another step deletes is not a blocker, and nothing can be
// forced.
type safeDeleteBatchPlanner struct {
	*safeDeletePlanner
}

// refuse stops the batch when a step's symbol resolves in no configuration or
// a use of a deleted symbol remains outside the deleted code.
func (p *safeDeleteBatchPlanner) refuse(blockers []types.Blocker) error {
	for i := range p.reqs {
		if !p.found[i] {
			return p.lookupErrs[i]
		}
	}

	if len(blockers) == 0 {
		return nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, "cannot safely delete: %d reference(s) remain outside the code this batch deletes", len(blockers))

	for i, blocker := range blockers {
		if i == maxListedBlockers {
			fmt.Fprintf(&b, "\n  …and %d more", len(blockers)-maxListedBlockers)
			break
		}

		fmt.Fprintf(&b, "\n  %s:%d%s", blocker.File, blocker.Line, blocker.Note())

		if blocker.Symbol != nil {
			fmt.Fprintf(&b, " uses %s", blocker.Symbol.Name)
		}
	}

	return &types.RefactorError{Type: types.InvalidOperation, Message: b.String()}
}
