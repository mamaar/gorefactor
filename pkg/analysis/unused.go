package analysis

import (
	"cmp"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"log/slog"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mamaar/gorefactor/pkg/types"
)

// UnusedCause says why a symbol is unused. Later constants are stronger
// evidence that something still refers to it.
type UnusedCause int

const (
	CauseNoReferences UnusedCause = iota
	CauseOnlyDeclarations
	CauseReceiverUnused
	CauseOnlyTests
	CauseOnlyUnusedCode
)

var causeReasons = [...]string{
	CauseNoReferences:     "No references found",
	CauseOnlyDeclarations: "Only referenced in declarations",
	CauseReceiverUnused:   "Receiver type is unused",
	CauseOnlyTests:        "Only referenced from tests",
	CauseOnlyUnusedCode:   "Only referenced from unused code",
}

func (c UnusedCause) String() string { return causeReasons[c] }

// UnusedSymbol represents an unused symbol in the codebase
type UnusedSymbol struct {
	Symbol       *types.Symbol
	SafeToDelete bool // True if unexported and safe to remove
	Cause        UnusedCause
	Reason       string // Cause as text
	// Referrers are up to five declarations that refer to the symbol without
	// keeping it alive: unused code and tests.
	Referrers []*types.Symbol
	// UnusedCallers are all the non-test declarations that refer to the symbol,
	// or to a method of it from outside the type. All of them are unused too.
	UnusedCallers []*types.Symbol
	// RuntimeValue is set on a constant that a value known only at run time may
	// equal, to a site in live code where such values enter its type.
	RuntimeValue *ImplicitUse
	// Generated is set when the symbol is declared in a generated file, which
	// only its generator can change.
	Generated bool
}

// UnusedAnalyzer finds unused symbols in the workspace
type UnusedAnalyzer struct {
	workspace       *types.Workspace
	resolver        *SymbolResolver
	includeExported bool
	rootMarkers     []string
	rootPackages    []string
	keepTestSupport bool
	index           *ReferenceIndex
	within          *types.SymbolKey
	methodCheck     MethodCheck
}

// MethodCheck returns, for each of the interface methods syms, the places that
// stop type-checking when it is dropped from its interface, or that use it
// without naming it. ok is false for a method that could not be checked.
type MethodCheck func(syms []*types.Symbol) []MethodSites

// MethodSites is the outcome of checking one interface method.
type MethodSites struct {
	Sites []token.Pos
	OK    bool
}

// SetMethodCheck gives the analyzer the check that judges the interface methods
// no reference needs: one that stays whatever the references say is used. Without
// it interface methods are not reported.
func (ua *UnusedAnalyzer) SetMethodCheck(check MethodCheck) {
	ua.methodCheck = check
}

// SetWithin limits ReachableSites and ReachedFuncsWithin to what the declaration
// key reaches; the live types still come from the whole entry program.
func (ua *UnusedAnalyzer) SetWithin(key types.SymbolKey) {
	ua.within = &key
}

// SetIndex makes the analyzer use idx instead of building a reference index.
func (ua *UnusedAnalyzer) SetIndex(idx *ReferenceIndex) {
	ua.index = idx
}

// SetIncludeExported controls whether exported symbols are included in the analysis
func (ua *UnusedAnalyzer) SetIncludeExported(include bool) {
	ua.includeExported = include
}

// SetRootMarkers makes a test function that calls one of markers, given as
// "importpath.Func", keep alive everything it reaches, so tests gated by such a
// function count as entry points.
func (ua *UnusedAnalyzer) SetRootMarkers(markers []string) {
	ua.rootMarkers = markers
}

// SetRootPackages makes the exported API of the packages with these import
// paths entry points, for packages bound to another language (gomobile).
func (ua *UnusedAnalyzer) SetRootPackages(importPaths []string) {
	ua.rootPackages = importPaths
}

// KeepTestSupport makes the uses in tests of another package count, so a package
// of test helpers is not reported for having only tests as users.
func (ua *UnusedAnalyzer) KeepTestSupport() {
	ua.keepTestSupport = true
}

// NewUnusedAnalyzer creates a new unused symbol analyzer
func NewUnusedAnalyzer(ws *types.Workspace, logger *slog.Logger) *UnusedAnalyzer {
	return &UnusedAnalyzer{
		workspace: ws,
		resolver:  NewSymbolResolver(ws, logger),
	}
}

// FindUnusedSymbols finds all unused symbols in the workspace. A symbol is
// unused unless live code outside test files references it; code that only
// unused code or tests reference is unused too.
func (ua *UnusedAnalyzer) FindUnusedSymbols() []*UnusedSymbol {
	g, idx, m := ua.prepare()

	m.followMarkedTests(g)
	m.markFrom(g, m.isRoot)

	r := &unusedReport{ua: ua, graph: g, marker: m, runtime: m.runtime, idx: idx, live: m.live, outside: outsideCallers(g, m.live), callers: deadCallers(g, m.live)}
	var unused []*UnusedSymbol

	var methods []*usageNode

	findings := make(map[*usageNode]*UnusedSymbol)

	for _, n := range g.nodes {
		u := r.symbolOf(n)

		switch {
		case u == nil:
		case n.ifaceMethod:
			methods = append(methods, n)
			findings[n] = u
		default:
			unused = append(unused, u)
		}
	}

	unused = append(unused, r.judged(methods, findings)...)

	slices.SortFunc(unused, compareUnused)

	return unused
}

// prepare builds the symbol tables, the reference index (unless one was set),
// the usage graph and a marker for it.
func (ua *UnusedAnalyzer) prepare() (*usageGraph, *ReferenceIndex, *marker) {
	for _, pkg := range ua.workspace.Packages {
		if pkg.Symbols != nil {
			continue
		}

		_ = ua.resolver.BuildSymbolTable(pkg)
	}

	idx := ua.index
	if idx == nil {
		idx = ua.resolver.BuildReferenceIndex()
	}

	g := buildUsageGraph(ua.workspace, ua.resolver, idx)
	g.addTestConversions(ua.workspace)

	conversions := collectConversions(ua.workspace, nil)
	m := &marker{
		ua:               ua,
		followed:         make(map[*usageNode]bool),
		live:             make(map[*usageNode]bool, len(g.nodes)),
		from:             make(map[*usageNode]*usageNode),
		includeExported:  ua.includeExported,
		ifaceMethodNames: interfaceMethodNames(ua.workspace, nil),
		conversions:      &InterfaceConversions{used: conversions.used},
		asserted:         InterfaceAssertions(ua.workspace, nil),
		markers:          markerMethods(ua.workspace),
		runtime:          conversions.runtimeValues(),
		embedded:         embeddedSources(ua.workspace),
	}

	return g, idx, m
}

func compareUnused(a, b *UnusedSymbol) int { return compareSymbols(a.Symbol, b.Symbol) }

// wellKnownMethodNames are the names of methods the standard library calls
// through interfaces that code in the workspace need not mention.
var wellKnownMethodNames = []string{
	"String", "Error", "Read", "Write", "Close", "Len", "Less", "Swap",
	"MarshalJSON", "UnmarshalJSON", "MarshalBinary", "UnmarshalBinary",
	"ServeHTTP", "RoundTrip",
}

// interfaceMethodNames returns the names of the methods declared by any
// interface type in the workspace, named or not, plus those of the interfaces
// the type-checked packages import, well-known standard library ones and those
// templates select. A method with such a name may be called through an
// interface or by reflection. Interface methods in the deleted nodes do not count.
func interfaceMethodNames(ws *types.Workspace, deleted map[ast.Node]bool) map[string]bool {
	names := make(map[string]bool)

	for _, common := range wellKnownMethodNames {
		names[common] = true
	}

	c := &interfaceMethodCollector{names: names, deleted: deleted}

	for _, pkg := range ws.Packages {
		for _, file := range indexedFiles(pkg) {
			ast.Walk(c, file.AST)
		}
	}

	for name := range externalMethodNames(ws, importedPackages(ws)) {
		names[name] = true
	}

	for name := range templateNames(ws) {
		names[name] = true
	}

	return names
}

// importedPackages returns the type-checked packages the workspace imports,
// transitively, that are not themselves in the workspace. A package is in the
// workspace by import path: the loader hands other packages a second build of
// a workspace package that a test cycle goes through. An external test package
// is the workspace's too.
func importedPackages(ws *types.Workspace) []*gotypes.Package {
	var imported []*gotypes.Package

	seen := make(map[*gotypes.Package]bool)

	ownTests := make(map[*gotypes.Package]bool)
	for _, pkg := range ws.Packages {
		ownTests[pkg.ExternalTestTypesPkg] = true
	}

	var walk func(p *gotypes.Package)

	walk = func(p *gotypes.Package) {
		if p == nil || seen[p] {
			return
		}

		seen[p] = true

		_, local := ws.ImportToPath[p.Path()]
		if !local && !ownTests[p] {
			imported = append(imported, p)
		}

		for _, imp := range p.Imports() {
			walk(imp)
		}
	}

	for _, pkg := range ws.Packages {
		walk(pkg.TypesPkg)
		walk(pkg.ExternalTestTypesPkg)
	}

	return imported
}

// interfaceMethodCollector adds the method names of every interface type it
// visits to names.
type interfaceMethodCollector struct {
	names   map[string]bool
	deleted map[ast.Node]bool
}

func (c *interfaceMethodCollector) Visit(n ast.Node) ast.Visitor {
	if c.deleted[n] {
		return nil
	}

	iface, ok := n.(*ast.InterfaceType)
	if !ok || iface.Methods == nil {
		return c
	}

	for _, field := range iface.Methods.List {
		if c.deleted[field] {
			continue
		}

		for _, name := range field.Names {
			c.names[name.Name] = true
		}
	}

	return c
}

// isTestEntryPoint reports whether go test calls the function symbol itself.
func isTestEntryPoint(symbol *types.Symbol) bool {
	return symbol.Kind == types.FunctionSymbol && strings.HasSuffix(symbol.File, "_test.go") && IsTestEntryPointName(symbol.Name)
}

// IsTestEntryPointName reports whether go test calls a function of a test file
// by this name: a Test, Benchmark, Fuzz or Example prefix not followed by a
// lower case letter.
func IsTestEntryPointName(name string) bool {
	for _, prefix := range []string{"Test", "Benchmark", "Fuzz", "Example"} {
		rest, ok := strings.CutPrefix(name, prefix)
		if ok {
			r, _ := utf8.DecodeRuneInString(rest)
			return !unicode.IsLower(r)
		}
	}

	return false
}

// marker finds the live declarations of a graph.
type marker struct {
	ua               *UnusedAnalyzer
	live             map[*usageNode]bool
	from             map[*usageNode]*usageNode // first node found to keep a node live; none for roots
	work             []*usageNode              // FIFO, so from gives shortest paths
	includeExported  bool
	followTests      bool                // also follow test-to-production edges
	followed         map[*usageNode]bool // test nodes whose test-to-production edges count
	ifaceMethodNames map[string]bool     // for test methods and packages that are not type-checked
	conversions      *InterfaceConversions
	asserted         map[token.Pos]ImplicitUse // interface methods a type assertion or type switch case names
	markers          map[token.Pos]bool        // interface methods that only tag a type
	runtime          *RuntimeValues
	embedded         map[string]ImplicitUse // Go files embedded by non-test code
}

// followMarkedTests lets the production edges of each test node that calls a
// root marker, and of the test helpers it calls, keep their targets alive.
func (m *marker) followMarkedTests(g *usageGraph) {
	if len(m.ua.rootMarkers) == 0 {
		return
	}

	var work []*usageNode

	for _, n := range g.nodes {
		if n.test && n.symbol != nil && n.symbol.Kind == types.FunctionSymbol && m.callsRootMarker(n) {
			m.followed[n] = true
			work = append(work, n)
		}
	}

	for len(work) > 0 {
		n := work[len(work)-1]
		work = work[:len(work)-1]

		for _, target := range n.out {
			if target.test && !m.followed[target] {
				m.followed[target] = true
				work = append(work, target)
			}
		}
	}
}

func (m *marker) callsRootMarker(n *usageNode) bool {
	for _, target := range n.testOut {
		if target.symbol != nil && slices.Contains(m.ua.rootMarkers, target.pkg.ImportPath+"."+target.name) {
			return true
		}
	}

	return false
}

// markFrom marks every declaration reachable from the nodes of g that isRoot accepts.
func (m *marker) markFrom(g *usageGraph, isRoot func(*usageNode) bool) {
	for _, n := range g.nodes {
		if isRoot(n) {
			m.mark(n, nil)
		}
	}

	for len(m.work) > 0 {
		n := m.work[0]
		m.work = m.work[1:]
		m.visit(n)
	}
}

func (m *marker) mark(n, parent *usageNode) {
	if n == nil || m.live[n] {
		return
	}

	m.live[n] = true
	if parent != nil {
		m.from[n] = parent
	}

	m.work = append(m.work, n)
}

// visit marks what the live node n keeps alive: what it references, a
// method's receiver type, and the kept methods of a type.
func (m *marker) visit(n *usageNode) {
	for _, target := range n.out {
		m.mark(target, n)
	}

	for _, target := range n.testOut {
		if m.testKeeps(n, target) {
			m.mark(target, n)
		}
	}

	m.mark(n.recv, n)

	for _, method := range n.methods {
		if m.isKeptMethod(method) {
			m.mark(method, n)
		}
	}
}

// testKeeps reports whether the use of target in the test declaration n keeps
// it alive.
func (m *marker) testKeeps(n, target *usageNode) bool {
	return m.followTests || m.followed[n] || (m.ua.keepTestSupport && target.pkg != n.pkg)
}

// isRoot reports whether n is live regardless of references.
func (m *marker) isRoot(n *usageNode) bool {
	switch n.name {
	case "main", "init", "_":
		return true
	}

	if n.cgoExport {
		return true
	}

	s := n.symbol
	if s == nil {
		return false
	}

	if isTestEntryPoint(s) {
		return true
	}

	if s.Kind == types.MethodSymbol {
		return n.recv == nil && m.isKeptMethod(n)
	}

	return s.Exported && m.keepsExported(n)
}

// keepsExported reports whether an exported declaration n is live regardless
// of references: exported symbols are not reported, n's package is a root, or
// its file is embedded.
func (m *marker) keepsExported(n *usageNode) bool {
	_, embedded := m.embedded[n.symbol.File]
	if !m.includeExported || embedded {
		return true
	}

	if !n.ifaceMethod {
		return slices.Contains(m.ua.rootPackages, n.pkg.ImportPath)
	}

	return slices.ContainsFunc(n.exposers(), func(t *usageNode) bool { return slices.Contains(m.ua.rootPackages, t.pkg.ImportPath) })
}

// isKeptMethod reports whether the method n is live whenever its receiver type
// is: it is exported and exported symbols are not reported, or non-test code
// can reach it through an interface (by name for test methods and where the
// package is not type-checked).
func (m *marker) isKeptMethod(n *usageNode) bool {
	s := n.symbol
	if s == nil || s.Kind != types.MethodSymbol {
		return false
	}

	if n.exported() && m.keepsExported(n) {
		return true
	}

	if n.ifaceMethod {
		return m.keepsInterfaceMethod(n)
	}

	if n.test || n.pkg.TypesInfo == nil {
		return m.ifaceMethodNames[s.Name]
	}

	return m.conversions.KeepsMethod(s.Position)
}

// keepsInterfaceMethod reports whether the interface method n stays whatever
// calls it: it cannot be judged, or removing it would change what a type
// assertion accepts or what a tagged type is.
func (m *marker) keepsInterfaceMethod(n *usageNode) bool {
	pos := n.symbol.Position
	_, asserted := m.asserted[pos]

	return n.test || n.pkg.TypesInfo == nil || m.ua.methodCheck == nil || asserted || m.markers[pos]
}

// unusedReport turns the dead nodes of a graph into findings.
type unusedReport struct {
	ua      *UnusedAnalyzer
	graph   *usageGraph
	marker  *marker
	runtime *RuntimeValues
	idx     *ReferenceIndex
	live    map[*usageNode]bool
	// outside holds, for a type, the strongest cause among references to its
	// methods from outside the type.
	outside map[*usageNode]UnusedCause
	// callers holds, per dead node, the non-test nodes that refer to it.
	callers map[*usageNode][]*usageNode
}

// deadCallers inverts the reference edges that lead to dead nodes.
func deadCallers(g *usageGraph, live map[*usageNode]bool) map[*usageNode][]*usageNode {
	callers := make(map[*usageNode][]*usageNode)

	for _, n := range g.nodes {
		if n.test {
			continue
		}

		for _, target := range n.out {
			if !live[target] && !slices.Contains(callers[target], n) {
				callers[target] = append(callers[target], n)
			}
		}
	}

	return callers
}

// outsideCallers finds, per dead receiver type, how its methods are referred
// to from outside the type's own methods.
func outsideCallers(g *usageGraph, live map[*usageNode]bool) map[*usageNode]UnusedCause {
	outside := make(map[*usageNode]UnusedCause)

	for _, n := range g.nodes {
		for _, target := range n.out {
			typ := target.recv
			if typ == nil || typ == n.recv || live[typ] {
				continue
			}

			outside[typ] = CauseOnlyUnusedCode
		}

		if n.recv != nil && !live[n.recv] && n.testRefs > 0 && outside[n.recv] < CauseOnlyTests {
			outside[n.recv] = CauseOnlyTests
		}
	}

	return outside
}

// symbolOf returns the finding for n, or nil when n is live or not reportable.
func (r *unusedReport) symbolOf(n *usageNode) *UnusedSymbol {
	s := n.symbol
	if s == nil || r.live[n] {
		return nil
	}

	if n.exported() && !r.ua.includeExported {
		return nil
	}

	if n.ifaceMethod && !r.live[n.recv] {
		return nil // the interface is reported
	}

	cause := r.causeOf(n)
	runtimeValue := r.runtimeValueOf(s)
	reason := cause.String()

	if n.ifaceMethod {
		reportedAs := *s
		reportedAs.Exported = n.exported()
		s = &reportedAs
		reason += interfaceMethodHint
	}

	return &UnusedSymbol{
		Symbol:        s,
		SafeToDelete:  !n.exported() && cause <= CauseOnlyDeclarations && runtimeValue == nil,
		RuntimeValue:  runtimeValue,
		Cause:         cause,
		Reason:        reason,
		Referrers:     r.referrersOf(n),
		UnusedCallers: r.unusedCallersOf(n),
		Generated:     n.generated,
	}
}

// interfaceMethodHint is appended to the reason of an interface method.
const interfaceMethodHint = "; safe_delete removes it from the interface, and with propagate also the implementations nothing else uses"

// judged completes the findings of the interface methods with what the check of
// the workspace without them finds, and drops those live code needs. Where the
// check fails only in tests or unused code, those are the cause.
func (r *unusedReport) judged(methods []*usageNode, findings map[*usageNode]*UnusedSymbol) []*UnusedSymbol {
	if len(methods) == 0 {
		return nil
	}

	slices.SortFunc(methods, func(a, b *usageNode) int { return compareSymbols(a.symbol, b.symbol) })

	syms := make([]*types.Symbol, len(methods))
	for i, n := range methods {
		syms[i] = n.symbol
	}

	var out []*UnusedSymbol

	checks := r.ua.methodCheck(syms)

	for i, n := range methods {
		if !checks[i].OK {
			continue
		}

		u := r.judgedBy(n, findings[n], checks[i].Sites)
		if u != nil {
			out = append(out, u)
		}
	}

	return out
}

// judgedBy returns the finding u for the interface method n completed with the
// sites that stop the check, or nil when live code needs the method.
func (r *unusedReport) judgedBy(n *usageNode, u *UnusedSymbol, sites []token.Pos) *UnusedSymbol {
	judged := *u

	for _, pos := range sites {
		owners := r.graph.enclosing(pos)
		if len(owners) == 0 {
			return nil
		}

		for _, owner := range owners {
			switch {
			case owner.test && r.marker.testKeeps(owner, n):
				return nil
			case owner.test:
				judged.Cause = max(judged.Cause, CauseOnlyTests)
			case r.live[owner]:
				return nil
			default:
				judged.Cause = max(judged.Cause, CauseOnlyUnusedCode)

				if owner.symbol != nil && !slices.Contains(judged.UnusedCallers, owner.symbol) {
					judged.UnusedCallers = append(judged.UnusedCallers, owner.symbol)
				}
			}

			if owner.symbol != nil && len(judged.Referrers) < MaxReferrers && !slices.Contains(judged.Referrers, owner.symbol) {
				judged.Referrers = append(judged.Referrers, owner.symbol)
			}
		}
	}

	judged.Reason = judged.Cause.String() + interfaceMethodHint
	judged.SafeToDelete = judged.SafeToDelete && judged.Cause <= CauseOnlyDeclarations

	return &judged
}

// runtimeValueOf returns the first site in live code where a run-time value may
// equal the constant s, or nil.
func (r *unusedReport) runtimeValueOf(s *types.Symbol) *ImplicitUse {
	for _, site := range r.runtime.Sites(s.Position) {
		for _, owner := range r.graph.enclosing(site.Pos) {
			if r.live[owner] {
				return &site
			}
		}
	}

	return nil
}

func (r *unusedReport) causeOf(n *usageNode) UnusedCause {
	switch {
	case n.prodRefs > 0:
		return CauseOnlyUnusedCode
	case n.testRefs > 0:
		return CauseOnlyTests
	}

	cause := r.declarationCause(n)
	if n.symbol.Kind == types.MethodSymbol && n.recv != nil && !r.live[n.recv] {
		cause = CauseReceiverUnused
	}

	return max(cause, r.outside[n])
}

// declarationCause tells whether anything but the declaration itself mentions
// the symbol.
func (r *unusedReport) declarationCause(n *usageNode) UnusedCause {
	s := n.symbol

	targetObj := r.ua.resolver.resolveTypesObject(s)
	if targetObj != nil {
		objEntries := r.idx.ObjectEntries(targetObj)
		if len(objEntries) > 0 {
			for i := range objEntries {
				if objEntries[i].Pos != s.Position {
					return CauseOnlyDeclarations
				}
			}

			return CauseNoReferences
		}
	}

	entries, _ := r.idx.NameEntries(s.Name)
	for i := range entries {
		entry := &entries[i]
		if entry.Pos == s.Position {
			continue
		}

		if entry.IsSelector {
			if r.ua.resolver.importAliasRefersToPackage(entry.PkgAlias, entry.File, s.Package) {
				return CauseOnlyDeclarations
			}
		} else if r.ua.resolver.isSamePackage(entry.File.Package, s.Package) {
			return CauseOnlyDeclarations
		}
	}

	return CauseNoReferences
}

// referrersOf returns up to MaxReferrers declarations that refer to n, or to a
// method of n when they are outside the type.
func (r *unusedReport) referrersOf(n *usageNode) []*types.Symbol {
	var out []*types.Symbol

	for _, src := range append([]*usageNode{n}, n.methods...) {
		for _, ref := range src.referrers {
			if len(out) == MaxReferrers {
				return out
			}

			if ref.symbol == nil || ref.recv == n || slices.Contains(out, ref.symbol) {
				continue
			}

			out = append(out, ref.symbol)
		}
	}

	return out
}

// unusedCallersOf returns the non-test declarations that refer to n, or to a
// method of n when they are outside the type, ordered by position.
func (r *unusedReport) unusedCallersOf(n *usageNode) []*types.Symbol {
	var out []*types.Symbol

	for _, src := range append([]*usageNode{n}, n.methods...) {
		for _, ref := range r.callers[src] {
			if ref.symbol == nil || ref == n || ref.recv == n || slices.Contains(out, ref.symbol) {
				continue
			}

			out = append(out, ref.symbol)
		}
	}

	slices.SortFunc(out, compareSymbols)

	return out
}

func compareSymbols(a, b *types.Symbol) int {
	return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Position, b.Position))
}
