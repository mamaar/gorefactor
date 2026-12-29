package refactor

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/ast/inspector"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/analyzers/srctext"
	"github.com/mamaar/gorefactor/pkg/types"
)

// The rule follows package initialization in the Go specification: again and
// again, the first variable in declaration order whose dependencies are all
// initialized is initialized next, one without a value too. Declaration order
// is that of the files as the compiler is given them. A move may only change
// what is observed when a variable whose initializer runs something changes
// place with one that runs something, reads what may change, or is reached by
// code that the dependencies do not show.

// InitOrderObstacle explains why the program may do something else once the
// variables among names, declared in the file at path, are declared in the file
// at to, or in another package when to is "". It returns "" when it cannot.
//
// Ceiling: build constraints are tried as the workspace's views combine them.
func (e *DefaultEngine) InitOrderObstacle(path, to string, names []string) (string, error) {
	views, err := e.WorkspaceSet().Views()
	if err != nil {
		return "", fmt.Errorf("check the initializers: %w", err)
	}

	for _, view := range views {
		file, pkg, err := view.Workspace.FindFile(path)
		if errors.Is(err, types.ErrFileNotFound) || err == nil && (file.Path != path || file.AST == nil) {
			continue
		}

		if err != nil {
			return "", fmt.Errorf("check the initializers: %w", err)
		}

		why, err := initObstacle(view, pkg, file, to, names)
		if err != nil || why != "" {
			return why, err
		}
	}

	return "", nil
}

// initUnit is what one step of the initialization of a package initializes.
type initUnit struct {
	file  *types.File
	names []*ast.Ident
	value ast.Expr // nil for a variable without one
	moved bool
	deps  []*initUnit

	run    ast.Node // what the initializer may do, or nil
	reads  bool     // the initializer reads what may change
	calls  bool     // it may call code that its dependencies do not show
	hidden bool     // such code may use the variable
}

// initGraph is the package variables of one view, in declaration order.
type initGraph struct {
	eval   *evaluator
	module string
	files  []*types.File
	units  []*initUnit
	unitOf map[gotypes.Object]*initUnit
	bodies map[gotypes.Object]*ast.BlockStmt // of the functions of the package
}

func initObstacle(view *analysis.View, pkg *types.Package, source *types.File, to string, names []string) (string, error) {
	if !slices.ContainsFunc(packageVars(source), func(v *ast.ValueSpec) bool {
		return slices.ContainsFunc(v.Names, func(id *ast.Ident) bool { return id.Name != "_" && slices.Contains(names, id.Name) })
	}) {
		return "", nil
	}

	eval, err := newEvaluator(view.Workspace, source.Path, view.Parser)
	if err != nil {
		return "", err
	}

	g := newInitGraph(eval, pkg, source)

	for _, u := range g.units {
		u.moved = u.file.Path == source.Path && slices.ContainsFunc(u.names, func(id *ast.Ident) bool {
			return id.Name != "_" && slices.Contains(names, id.Name)
		})
	}

	g.judge()

	old := positions(initOrder(g.units, make(map[*initUnit]bool)))

	if to == "" {
		for _, u := range g.units {
			// What reads memory or another package's variable may find
			// something else once it is initialized with another package.
			if u.moved && (u.run != nil || u.reads) {
				return g.reason(u), nil
			}
		}

		done := make(map[*initUnit]bool)
		for _, u := range g.units {
			done[u] = u.moved
		}

		now := positions(initOrder(g.units, done))
		for _, u := range g.units {
			if u.moved {
				now[u] = -1
			}
		}

		return g.reordered(old, now), nil
	}

	return g.reordered(old, positions(initOrder(redeclared(g.units, to), make(map[*initUnit]bool)))), nil
}

// reordered explains which initializers would see each other's work otherwise,
// given the steps of each variable before and after the move, or returns "".
func (g *initGraph) reordered(old, now map[*initUnit]int) string {
	for _, r := range g.units {
		if r.run == nil {
			continue
		}

		for _, o := range g.units {
			matters := o.run != nil || o.reads || r.calls && o.hidden
			if o == r || o.value == nil || !matters {
				continue
			}

			before := old[r] < old[o]
			if before == (now[r] < now[o]) {
				continue
			}

			first, then := r, o
			if !before {
				first, then = o, r
			}

			order := fmt.Sprintf("%s at %s would be initialized before %s at %s, not after it",
				then.names[0].Name, g.at(then), first.names[0].Name, g.at(first))

			switch {
			case o.moved:
				return cmp.Or(g.reason(o), g.reason(r)) + ", and " + order
			case r.moved:
				return g.reason(r) + ", and " + order
			default:
				return order + ", and initializers that do something run in that order"
			}
		}
	}

	return ""
}

// reason says what makes the time of u's initialization matter, or "".
func (g *initGraph) reason(u *initUnit) string {
	text := func(n ast.Node) string {
		return srctext.NodeText(g.eval.ws.FileSet, u.file.OriginalContent, n)
	}

	switch {
	case u.run != nil:
		return fmt.Sprintf("%s may do something when %s is initialized at %s", text(u.run), u.names[0].Name, g.at(u))
	case u.reads:
		return fmt.Sprintf("%s is initialized at %s from %s, which may differ at another time", u.names[0].Name, g.at(u), text(u.value))
	}

	return ""
}

func (g *initGraph) at(u *initUnit) string {
	pos := g.eval.ws.FileSet.Position(u.names[0].Pos())
	return fmt.Sprintf("%s:%d", filepath.Base(pos.Filename), pos.Line)
}

// compareFiles orders files as the compiler is given them: by name, the test
// files after the others and those that import "C" after both.
func compareFiles(a string, aCgo bool, b string, bCgo bool) int {
	group := func(path string, cgo bool) int {
		switch {
		case cgo:
			return 2
		case strings.HasSuffix(path, "_test.go"):
			return 1
		}

		return 0
	}

	return cmp.Or(cmp.Compare(group(a, aCgo), group(b, bCgo)), strings.Compare(filepath.Base(a), filepath.Base(b)))
}

func usesCgo(file *types.File) bool {
	return analysis.ConstraintOf(&analysis.SourceFile{Name: filepath.Base(file.Path), AST: file.AST}).Cgo
}

// newInitGraph reads the variables of the package of source, with those of its
// test files when source is one.
func newInitGraph(eval *evaluator, pkg *types.Package, source *types.File) *initGraph {
	g := &initGraph{
		eval:   eval,
		unitOf: make(map[gotypes.Object]*initUnit),
		bodies: make(map[gotypes.Object]*ast.BlockStmt),
	}

	if eval.ws.Module != nil {
		g.module = eval.ws.Module.Path
	}

	all := slices.Collect(maps.Values(pkg.Files))
	if strings.HasSuffix(source.Path, "_test.go") {
		all = slices.AppendSeq(all, maps.Values(pkg.TestFiles))
	}

	for _, f := range all {
		if f.AST != nil && f.AST.Name.Name == source.AST.Name.Name {
			g.files = append(g.files, f)
		}
	}

	slices.SortFunc(g.files, func(a, b *types.File) int { return compareFiles(a.Path, usesCgo(a), b.Path, usesCgo(b)) })

	for _, file := range g.files {
		for _, spec := range packageVars(file) {
			g.addUnits(file, spec)
		}

		for _, d := range file.AST.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				g.bodies[eval.info.Defs[fn.Name]] = fn.Body
			}
		}
	}

	return g
}

func (g *initGraph) addUnits(file *types.File, spec *ast.ValueSpec) {
	add := func(value ast.Expr, names ...*ast.Ident) {
		u := &initUnit{file: file, names: names, value: value}
		g.units = append(g.units, u)

		for _, id := range names {
			g.unitOf[g.eval.info.Defs[id]] = u
		}
	}

	switch {
	case len(spec.Values) == 1 && len(spec.Names) > 1:
		add(spec.Values[0], spec.Names...)
	case len(spec.Values) == 0:
		for _, id := range spec.Names {
			add(nil, id)
		}
	default:
		for i, id := range spec.Names {
			add(spec.Values[i], id)
		}
	}
}

// refs returns the package variables and functions that n names.
func (g *initGraph) refs(n ast.Node) []gotypes.Object {
	var out []gotypes.Object

	inspectIdents(n, func(id *ast.Ident) {
		switch obj := g.eval.info.Uses[id].(type) {
		case *gotypes.Func:
			out = append(out, obj.Origin())
		case *gotypes.Var:
			out = append(out, obj)
		}
	})

	return out
}

// reachedFrom calls visit for what n names, itself or through the functions it
// names, once each.
func (g *initGraph) reachedFrom(n ast.Node, seen map[gotypes.Object]bool, visit func(gotypes.Object)) {
	for _, obj := range g.refs(n) {
		if seen[obj] {
			continue
		}

		seen[obj] = true

		visit(obj)

		if body := g.bodies[obj]; body != nil {
			g.reachedFrom(body, seen, visit)
		}
	}
}

// judge fills in what each unit depends on and does.
func (g *initGraph) judge() {
	changing := g.changingVars()
	changes := func(v *gotypes.Var) bool { return v.Pkg() != g.eval.typesPkg || changing[v] }

	for _, u := range g.units {
		if u.value == nil {
			continue
		}

		u.run = g.eval.firstRun(u.value)
		u.reads = g.eval.mayRead(u.value, changes)
		u.calls = g.callsUnseen(u.value)

		g.reachedFrom(u.value, make(map[gotypes.Object]bool), func(obj gotypes.Object) {
			if dep := g.unitOf[obj]; dep != nil && dep != u {
				u.deps = append(u.deps, dep)
			}

			if body := g.bodies[obj]; body != nil {
				u.calls = u.calls || g.callsUnseen(body)
			}
		})
	}

	g.markHidden()
}

// changingVars returns the package variables that are assigned, in part too,
// or have their address taken.
func (g *initGraph) changingVars() map[*gotypes.Var]bool {
	files := make([]*ast.File, len(g.files))
	for i, f := range g.files {
		files[i] = f.AST
	}

	out := make(map[*gotypes.Var]bool)

	for c := range inspector.New(files).Root().Preorder((*ast.Ident)(nil)) {
		v, ok := g.eval.info.Uses[c.Node().(*ast.Ident)].(*gotypes.Var)
		if ok && g.unitOf[v] != nil && g.eval.writeOrAliasAt(c) != "" {
			out[v] = true
		}
	}

	return out
}

// mayRead reports whether value, without the function literals in it, reads a
// variable that changes holds for or memory through a reference, or may panic.
func (e *evaluator) mayRead(value ast.Expr, changes func(*gotypes.Var) bool) bool {
	found := e.readsMemory(value, changes)

	ast.Inspect(value, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.SliceExpr, *ast.TypeAssertExpr:
			found = true
		case *ast.BinaryExpr:
			found = found || e.info.Types[n].Value == nil && e.binaryMayPanic(n)
		case *ast.CallExpr:
			if e.info.Types[n.Fun].IsType() {
				break
			}

			// A function that is given a reference may read what it refers to.
			for _, arg := range n.Args {
				var id *ast.Ident

				switch a := ast.Unparen(arg).(type) {
				case *ast.Ident:
					id = a
				case *ast.SelectorExpr:
					id = a.Sel
				default:
					continue
				}

				v, ok := e.info.Uses[id].(*gotypes.Var)
				if ok {
					switch v.Type().Underlying().(type) {
					case *gotypes.Slice, *gotypes.Map, *gotypes.Pointer:
						found = true
					}
				}
			}
		}

		return true
	})

	return found
}

// callsUnseen reports whether running n may call code of the package that n
// does not name: through an interface or a function value, or by way of
// another package that is given more than basic values or may hold some.
func (g *initGraph) callsUnseen(n ast.Node) bool {
	info := g.eval.info
	found := false

	ast.Inspect(n, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || found || info.Types[call.Fun].IsType() || info.Types[call.Fun].IsBuiltin() || g.eval.harmless(call) {
			return !found
		}

		if _, literal := ast.Unparen(call.Fun).(*ast.FuncLit); literal {
			return true
		}

		fn, receiver := calledFunc(info, call)
		// A method of an interface is promoted to what embeds it.
		if fn == nil || fn.Signature().Recv() != nil && gotypes.IsInterface(fn.Signature().Recv().Type()) {
			found = true
			return false
		}

		if fn.Pkg() == g.eval.typesPkg {
			return true
		}

		first, _, _ := strings.Cut(fn.Pkg().Path(), "/")
		given := call.Args

		if receiver != nil {
			given = append(slices.Clip(given), receiver)
		}

		found = strings.Contains(first, ".") || g.module != "" && first == strings.Split(g.module, "/")[0] ||
			slices.ContainsFunc(given, func(x ast.Expr) bool {
				_, basic := info.TypeOf(x).Underlying().(*gotypes.Basic)
				return !basic
			})

		return !found
	})

	return found
}

// calledFunc returns the function or method that call names, with what it is
// called on, or nil for a call of a function value.
func calledFunc(info *gotypes.Info, call *ast.CallExpr) (fn *gotypes.Func, receiver ast.Expr) {
	fun := ast.Unparen(call.Fun)

	switch x := fun.(type) {
	case *ast.IndexExpr:
		fun = x.X
	case *ast.IndexListExpr:
		fun = x.X
	}

	switch x := fun.(type) {
	case *ast.Ident:
		fn, _ = info.Uses[x].(*gotypes.Func)
	case *ast.SelectorExpr:
		fn, _ = info.Uses[x.Sel].(*gotypes.Func)
		if info.Selections[x] != nil {
			receiver = x.X
		}
	}

	return fn, receiver
}

// markHidden marks the variables with a value that code may use which is not
// called by name: methods, function literals and functions used as values.
func (g *initGraph) markHidden() {
	info := g.eval.info
	seen := make(map[gotypes.Object]bool)
	mark := func(obj gotypes.Object) {
		if u := g.unitOf[obj]; u != nil {
			u.hidden = true
		}
	}

	called := make(map[*ast.Ident]bool)

	for _, file := range g.files {
		ast.Inspect(file.AST, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Recv != nil && n.Body != nil {
					g.reachedFrom(n.Body, seen, mark)
				}
			case *ast.FuncLit:
				g.reachedFrom(n.Body, seen, mark)
			case *ast.CallExpr:
				switch fun := ast.Unparen(n.Fun).(type) {
				case *ast.Ident:
					called[fun] = true
				case *ast.SelectorExpr:
					called[fun.Sel] = true
				}
			case *ast.Ident:
				fn, ok := info.Uses[n].(*gotypes.Func)
				if ok && !called[n] && g.bodies[fn.Origin()] != nil {
					g.reachedFrom(g.bodies[fn.Origin()], seen, mark)
				}
			}

			return true
		})
	}
}

// redeclared returns units, in declaration order, as they are once the moved
// ones are declared in the file at to.
func redeclared(units []*initUnit, to string) []*initUnit {
	var staying, moved []*initUnit

	for _, u := range units {
		if u.moved {
			moved = append(moved, u)
		} else {
			staying = append(staying, u)
		}
	}

	i := slices.IndexFunc(staying, func(u *initUnit) bool { return compareFiles(u.file.Path, usesCgo(u.file), to, false) > 0 })
	if i < 0 {
		i = len(staying)
	}

	return slices.Insert(staying, i, moved...)
}

// initOrder returns the units that done does not hold for, given in declaration
// order, in the order they are initialized.
func initOrder(units []*initUnit, done map[*initUnit]bool) []*initUnit {
	var order []*initUnit

	// Ceiling: quadratic in the variables of the package.
	for {
		i := slices.IndexFunc(units, func(u *initUnit) bool {
			return !done[u] && !slices.ContainsFunc(u.deps, func(d *initUnit) bool { return !done[d] })
		})
		if i < 0 {
			return order
		}

		done[units[i]] = true
		order = append(order, units[i])
	}
}

func positions(order []*initUnit) map[*initUnit]int {
	out := make(map[*initUnit]int, len(order))
	for i, u := range order {
		out[u] = i
	}

	return out
}

// packageVars returns the specs of the package variables that file declares.
func packageVars(file *types.File) []*ast.ValueSpec {
	var out []*ast.ValueSpec

	if file.AST == nil {
		return nil
	}

	for _, d := range file.AST.Decls {
		gen, ok := d.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}

		for _, spec := range gen.Specs {
			out = append(out, spec.(*ast.ValueSpec))
		}
	}

	return out
}
