// Package semantics answers questions about what the functions of a workspace
// call, read, write and pass on, from their SSA form. It reports facts with the
// source positions they come from, and says of each whether it is certain.
//
// Function bodies are known for workspace packages only. What code outside them
// does is reported as unknown, never assumed harmless.
package semantics

import (
	"cmp"
	"context"
	"fmt"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// Program is the SSA form of a workspace under one build configuration, with
// the call graph and function summaries computed from it on first use.
type Program struct {
	ssa  *analysis.SSAProgram
	fset *token.FileSet

	inside map[string]bool // import paths of the workspace packages
	funcs  []*ssa.Function // every function, ordered by id
	ids    map[*ssa.Function]string
	// orders holds what functions are ordered by, and copies the place of each
	// copy of a package among all, which tells copies of a function apart.
	orders map[*ssa.Function]string
	copies map[*gotypes.Package]int
	// byID holds the functions of an id: the instances of a generic function,
	// and the copies in the variants of a package compiled with tests.
	byID map[string][]*ssa.Function

	// mu serializes queries, which fill the fields below and intern paths.
	// Split it if concurrent queries ever wait on each other noticeably.
	mu        sync.Mutex
	ctx       context.Context // of the query that holds mu
	graph     *siteGraph
	summaries map[*ssa.Function]*summary
	groups    []callGroup
	depthOf   map[string]int
	// above holds, as a bit set over owners, the callers of each function that
	// make closures.
	above  map[*ssa.Function][]uint64
	owners map[*ssa.Function]int
	paths  *pathTable
}

// Load returns the program of v, with its test files if includeTests, built
// again only after a source of v changed.
func Load(ctx context.Context, v *analysis.View, includeTests bool) (*Program, error) {
	key := "semantics"
	if includeTests {
		key = "semantics with tests"
	}

	p, err := v.Derived(key, func() (any, error) {
		// A view whose type information was dropped still counts as checked.
		if !hasTypes(v.Workspace) {
			v.ReleaseTypeInfo()
		}

		err := v.Parser.EnsureAllTypeCheckedContext(ctx, v.Workspace)
		if err != nil {
			return nil, err
		}

		return build(v.Workspace, includeTests)
	})
	if err != nil {
		return nil, fmt.Errorf("load semantics: %w", err)
	}

	return p.(*Program), nil
}

// canceled is what a query panics with when its context ends. Summaries are
// only ever left out whole, so the next query goes on from there.
type canceled struct{ err error }

// lock starts a query, which ends with unlock.
func (p *Program) lock(ctx context.Context) {
	p.mu.Lock()
	p.ctx = ctx
}

// unlock ends a query. It sets err when the query was canceled.
func (p *Program) unlock(err *error) {
	p.mu.Unlock()

	r := recover()
	if r == nil {
		return
	}

	c, ok := r.(canceled)
	if !ok {
		panic(r)
	}

	*err = c.err
}

// checkCanceled ends the query when its context has.
func (p *Program) checkCanceled() {
	err := p.ctx.Err()
	if err != nil {
		panic(canceled{err})
	}
}

func hasTypes(ws *types.Workspace) bool {
	return !slices.ContainsFunc(packagesOf(ws), func(pkg *types.Package) bool { return pkg.TypesChecked && pkg.TypesPkg == nil })
}

func packagesOf(ws *types.Workspace) []*types.Package {
	pkgs := make([]*types.Package, 0, len(ws.Packages))
	for _, pkg := range ws.Packages {
		pkgs = append(pkgs, pkg)
	}

	return pkgs
}

func build(ws *types.Workspace, includeTests bool) (*Program, error) {
	sp, err := analysis.BuildSSA(ws, packagesOf(ws), includeTests)
	if err != nil {
		return nil, err
	}

	p := &Program{
		ssa:       sp,
		fset:      ws.FileSet,
		inside:    make(map[string]bool),
		ids:       make(map[*ssa.Function]string),
		orders:    make(map[*ssa.Function]string),
		copies:    make(map[*gotypes.Package]int),
		byID:      make(map[string][]*ssa.Function),
		paths:     newPathTable(),
		summaries: make(map[*ssa.Function]*summary),
	}
	for _, pkg := range ws.Packages {
		p.inside[pkg.ImportPath] = true
	}

	for i, pkg := range sp.Created {
		p.copies[pkg.Pkg] = i
	}

	for fn := range p.allFunctions() {
		p.funcs = append(p.funcs, fn)
		p.ids[fn] = p.idOf(fn)
	}

	p.funcs = p.ordered(p.funcs)

	for _, fn := range p.funcs {
		if !isWrapper(fn) {
			p.byID[p.ids[fn]] = append(p.byID[p.ids[fn]], fn)
		}
	}

	for id, fns := range p.byID {
		p.byID[id] = withoutInstantiated(fns)
	}

	return p, nil
}

// orderOf returns what fn is ordered by: its id, what tells instances apart,
// and the copies of the packages it is made of.
func (p *Program) orderOf(fn *ssa.Function) string {
	order, ok := p.orders[fn]
	if ok {
		return order
	}

	var b strings.Builder

	fmt.Fprintf(&b, "%s\x00%s\x00%s", p.idFor(fn), fn.String(), packageOf(fn))

	add := func(t gotypes.Type) {
		named := namedOf(t)
		if named != nil {
			fmt.Fprintf(&b, "\x00%06d", p.copies[named.Obj().Pkg()])
		}
	}

	outer := fn
	for outer.Parent() != nil {
		outer = outer.Parent()
	}

	if outer.Object() != nil {
		fmt.Fprintf(&b, "\x00%06d", p.copies[outer.Object().Pkg()])
	}

	if outer.Pkg != nil {
		fmt.Fprintf(&b, "\x00%06d", p.copies[outer.Pkg.Pkg])
	}

	for _, t := range outer.TypeArgs() {
		add(t)
	}

	for v := range outer.Signature.Params().Variables() {
		add(v.Type())
	}

	if outer.Signature.Recv() != nil {
		add(outer.Signature.Recv().Type())
	}

	at := p.position(fn.Pos())
	fmt.Fprintf(&b, "\x00%s\x00%09d\x00%09d", at.File, at.Line, at.Column)

	p.orders[fn] = b.String()

	return p.orders[fn]
}

// withoutInstantiated drops the body of a generic function when it has
// instances, which say more: the methods its type arguments have.
func withoutInstantiated(fns []*ssa.Function) []*ssa.Function {
	if !slices.ContainsFunc(fns, func(fn *ssa.Function) bool { return !isGeneric(fn) }) {
		return fns
	}

	return slices.DeleteFunc(fns, isGeneric)
}

// isGeneric reports whether fn is the uninstantiated body of a generic
// function, or a closure in one.
func isGeneric(fn *ssa.Function) bool {
	for fn.Parent() != nil {
		fn = fn.Parent()
	}

	if fn.TypeParams().Len() > 0 && len(fn.TypeArgs()) == 0 {
		return true
	}

	recv := fn.Signature.Recv()
	if recv == nil || fn.Origin() != nil && fn.Origin() != fn {
		return false
	}

	named := namedOf(recv.Type())

	return named != nil && named.TypeParams().Len() > 0
}

// allFunctions returns what [ssautil.AllFunctions] does and the methods nothing
// refers to, which it leaves out for unexported and generic types.
func (p *Program) allFunctions() map[*ssa.Function]bool {
	fns := ssautil.AllFunctions(p.ssa.Prog)

	var visit func(fn *ssa.Function)

	visit = func(fn *ssa.Function) {
		if fn == nil || fns[fn] {
			return
		}

		fns[fn] = true

		var ops []*ssa.Value

		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				ops = instr.Operands(ops[:0])
				for _, op := range ops {
					f, _ := (*op).(*ssa.Function)
					visit(f)
				}
			}
		}
	}

	for _, pkg := range p.ssa.Prog.AllPackages() {
		for _, member := range pkg.Members {
			t, ok := member.(*ssa.Type)
			if !ok {
				continue
			}

			named, ok := t.Type().(*gotypes.Named)
			if !ok || gotypes.IsInterface(named) {
				continue
			}

			for m := range named.Methods() {
				visit(p.ssa.Prog.FuncValue(m))
			}
		}
	}

	return fns
}

// idOf names a function by package path, receiver type and name, as in
// "example.com/m/billing.Invoice.Charge"; a closure adds "$1" to the function
// it is written in, and an external test package "_test" to the path.
func (p *Program) idOf(fn *ssa.Function) string {
	parent := fn.Parent()
	if parent != nil {
		return p.idOf(parent) + "$" + fn.Name()[strings.LastIndexByte(fn.Name(), '$')+1:]
	}

	name := fn.Name()
	recv := fn.Signature.Recv()

	obj, ok := fn.Object().(*gotypes.Func)
	if ok {
		name = obj.Name()
		recv = obj.Signature().Recv()
	}

	if recv != nil {
		named := namedOf(recv.Type())
		if named != nil {
			name = named.Obj().Name() + "." + name
		}
	}

	return cmp.Or(packageOf(fn), "builtin") + "." + name
}

// packageOf returns the import path of the package fn is declared in, with
// "_test" added for an external test package.
func packageOf(fn *ssa.Function) string {
	for fn.Parent() != nil {
		fn = fn.Parent()
	}

	var pkg *gotypes.Package

	switch {
	case fn.Object() != nil:
		pkg = fn.Object().Pkg()
	case fn.Pkg != nil:
		pkg = fn.Pkg.Pkg
	case fn.Origin() != nil && fn.Origin().Pkg != nil:
		pkg = fn.Origin().Pkg.Pkg
	}

	if pkg == nil {
		return ""
	}

	if strings.HasSuffix(pkg.Name(), "_test") && !strings.HasSuffix(pkg.Path(), "_test") {
		return pkg.Path() + "_test"
	}

	return pkg.Path()
}

// isInside reports whether fn is declared in the workspace.
func (p *Program) isInside(fn *ssa.Function) bool {
	return p.inside[strings.TrimSuffix(packageOf(fn), "_test")] || p.inside[packageOf(fn)]
}

// isWrapper reports whether fn is a function the SSA builder made to call
// another one with an adapted receiver or type arguments.
func isWrapper(fn *ssa.Function) bool {
	for _, prefix := range []string{"wrapper for", "thunk for", "bound method wrapper for", "instantiation wrapper of"} {
		if strings.HasPrefix(fn.Synthetic, prefix) {
			return true
		}
	}

	return false
}

// isInitializer reports whether fn sets the package variables of a package.
func isInitializer(fn *ssa.Function) bool { return fn.Name() == "init" && fn.Synthetic != "" }

// namedOf returns the named type t is or points to, or nil.
func namedOf(t gotypes.Type) *gotypes.Named {
	t = gotypes.Unalias(t)

	ptr, ok := t.(*gotypes.Pointer)
	if ok {
		t = gotypes.Unalias(ptr.Elem())
	}

	named, _ := t.(*gotypes.Named)

	return named
}

// Position is a place in a source file.
type Position struct {
	File   string `json:"file,omitempty"`
	Line   int    `json:"line,omitempty"`
	Column int    `json:"column,omitempty"`
}

func (p *Program) position(pos token.Pos) Position {
	at := p.fset.Position(pos)
	return Position{File: at.Filename, Line: at.Line, Column: at.Column}
}

func comparePositions(a, b Position) int {
	return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
}

// Bodiless lists the workspace packages whose code is not analysed, and why.
// What their functions do is unknown.
func (p *Program) Bodiless() []analysis.BodilessPackage { return p.ssa.Bodiless }

// resolve returns the id of the one function symbol means: an id, or a
// function, Type.Method or method name, declared in the package with import
// path pkg when that is given.
func (p *Program) resolve(symbol, pkg string) (string, error) {
	if len(p.byID[symbol]) > 0 {
		return symbol, nil
	}

	var functions, methods []string

	for id, fns := range p.byID {
		path := packageOf(fns[0])
		if !p.isInside(fns[0]) || pkg != "" && path != pkg {
			continue
		}

		name := id[len(path)+1:]

		_, method, isMethod := strings.Cut(name, ".")

		switch {
		case name == symbol:
			functions = append(functions, id)
		case isMethod && method == symbol:
			methods = append(methods, id)
		}
	}

	found := functions
	if len(found) == 0 {
		found = methods
	}

	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return "", p.notFound(symbol, pkg)
	}

	slices.Sort(found)

	return "", &types.RefactorError{
		Type:    types.InvalidOperation,
		Message: fmt.Sprintf("%s is ambiguous, pass one of: %s", symbol, strings.Join(found, ", ")),
	}
}

func (p *Program) notFound(symbol, pkg string) error {
	typeName, method, dotted := strings.Cut(symbol, ".")

	for _, sp := range p.ssa.Prog.AllPackages() {
		if !dotted || !p.inside[sp.Pkg.Path()] || pkg != "" && sp.Pkg.Path() != pkg {
			continue
		}

		tn, ok := sp.Pkg.Scope().Lookup(typeName).(*gotypes.TypeName)
		if !ok || !gotypes.IsInterface(tn.Type()) {
			continue
		}

		obj, _, _ := gotypes.LookupFieldOrMethod(tn.Type(), false, sp.Pkg, method)
		if obj != nil {
			return &types.RefactorError{
				Type:    types.InvalidOperation,
				Message: symbol + " is an interface method and has no body; name an implementation, as find_implementations lists them",
			}
		}
	}

	msg := "function not found: " + symbol
	if pkg != "" {
		msg += " in " + pkg
	}

	return notInWorkspace("%s", msg)
}

// notInWorkspace is the error for a name that another build configuration may
// declare.
func notInWorkspace(format string, args ...any) error {
	return &types.RefactorError{Type: types.SymbolNotFound, Message: fmt.Sprintf(format, args...)}
}
