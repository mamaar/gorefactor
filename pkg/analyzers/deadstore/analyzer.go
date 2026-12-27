// Package deadstore finds the assignments to local variables that nothing
// reads.
package deadstore

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"reflect"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/cfg"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
)

// Store is an assignment whose value is never read.
type Store struct {
	Name        *ast.Ident
	Overwritten bool // another assignment follows on some path
	ZeroDefine  bool // a ":=" of a literal zero value or nil
}

// Analyzer collects the dead stores of a package. A variable whose address is
// taken or that a closure holds counts as read from then on.
var Analyzer = &analysis.Analyzer{
	Name:       "deadstore",
	Doc:        "collects assignments whose value is never read",
	Run:        run,
	ResultType: reflect.TypeFor[[]Store](),
}

func run(pass *analysis.Pass) (any, error) {
	var stores []Store

	recovering := recovering(pass)

	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			switch fn := n.(type) {
			case *ast.FuncDecl:
				if fn.Body != nil {
					f := newFunction(pass, fn.Recv, fn.Type, fn.Body, recovering)
					stores = append(stores, f.deadStores()...)
				}
			case *ast.FuncLit:
				f := newFunction(pass, nil, fn.Type, fn.Body, recovering)
				stores = append(stores, f.deadStores()...)
			}

			return true
		})
	}

	return stores, nil
}

// recovering tells of each function the package declares whether it calls
// recover.
func recovering(pass *analysis.Pass) map[types.Object]bool {
	found := make(map[types.Object]bool)

	for _, file := range pass.Files {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				found[pass.TypesInfo.Defs[fn.Name]] = callsRecover(pass.TypesInfo, fn.Body)
			}
		}
	}

	return found
}

func callsRecover(info *types.Info, n ast.Node) bool {
	found := false

	ast.Inspect(n, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && isBuiltin(info, call, "recover") {
			found = true
		}

		return !found
	})

	return found
}

func isBuiltin(info *types.Info, call *ast.CallExpr, name string) bool {
	b, ok := typeutil.Callee(info, call).(*types.Builtin)

	return ok && b.Name() == name
}

type kind int

const (
	read   kind = iota
	write       // by the assignment at name, or by a return statement
	escape      // the variable can be read at any later time
)

type event struct {
	kind kind
	v    *types.Var
	name *ast.Ident // of a write that can be reported
	zero bool       // the write is a ":=" of a literal zero
}

type function struct {
	info *types.Info
	body *ast.BlockStmt
	// vars holds the variables the function declares, its closures' left out.
	vars    map[*types.Var]bool
	results []*types.Var // the named results
	graph   *cfg.CFG
	events  map[*cfg.Block][]event
	// later holds the expressions that the graph lists where they are not
	// assigned: range keys and values, and what a select case receives into.
	later map[ast.Expr]bool
	// measured holds what constant expressions, unsafe.Sizeof for one, mention.
	measured map[*types.Var]bool
}

func newFunction(pass *analysis.Pass, recv *ast.FieldList, typ *ast.FuncType, body *ast.BlockStmt,
	recovering map[types.Object]bool) *function {
	f := &function{
		info:   pass.TypesInfo,
		body:   body,
		vars:   make(map[*types.Var]bool),
		events: make(map[*cfg.Block][]event),
		later:  make(map[ast.Expr]bool),
	}
	f.measured = make(map[*types.Var]bool)

	for _, fields := range []*ast.FieldList{recv, typ.Params, typ.Results} {
		if fields == nil {
			continue
		}

		for _, field := range fields.List {
			for _, name := range field.Names {
				if v, ok := f.info.Defs[name].(*types.Var); ok && name.Name != "_" {
					f.vars[v] = true

					if fields == typ.Results {
						f.results = append(f.results, v)
					}
				}
			}
		}
	}

	f.declarations()
	f.graph = cfg.New(body, func(call *ast.CallExpr) bool { return mayReturn(f.info, call) })

	for _, block := range f.graph.Blocks {
		f.addBlock(block)
	}

	// A panic that is recovered returns the results as they are.
	if f.recovers(recovering) {
		entry := f.graph.Blocks[0]

		var escapes []event
		for _, v := range f.results {
			escapes = append(escapes, event{kind: escape, v: v})
		}

		f.events[entry] = append(escapes, f.events[entry]...)
	}

	return f
}

// declarations adds the variables the body declares and notes what is assigned
// later than the graph says.
func (f *function) declarations() {
	ast.Inspect(f.body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.Ident:
			if v, ok := f.info.Defs[n].(*types.Var); ok && !v.IsField() && n.Name != "_" {
				f.vars[v] = true
			}
		case *ast.RangeStmt:
			f.later[n.Key], f.later[n.Value] = true, true
		case *ast.CommClause:
			if a, ok := n.Comm.(*ast.AssignStmt); ok {
				f.later[a.Lhs[0]] = true
			}
		}

		return true
	})
}

// recovers reports whether a deferred call may recover, which one whose body
// cannot be read is taken to do.
func (f *function) recovers(recovering map[types.Object]bool) bool {
	found := false

	ast.Inspect(f.body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.DeferStmt:
			found = found || mayRecover(f.info, n.Call, recovering)
		}

		return !found
	})

	return found
}

func mayRecover(info *types.Info, call *ast.CallExpr, recovering map[types.Object]bool) bool {
	if lit, ok := ast.Unparen(call.Fun).(*ast.FuncLit); ok {
		return callsRecover(info, lit.Body)
	}

	switch callee := typeutil.Callee(info, call).(type) {
	case *types.Builtin:
		return false
	case *types.Func:
		recovers, declared := recovering[callee.Origin()]

		return recovers || !declared
	}

	return true
}

// mayReturn reports whether call is not one that always ends the goroutine.
func mayReturn(info *types.Info, call *ast.CallExpr) bool {
	if isBuiltin(info, call, "panic") {
		return false
	}

	fn, ok := typeutil.Callee(info, call).(*types.Func)
	if !ok {
		return true
	}

	switch fn.FullName() {
	case "os.Exit", "runtime.Goexit", "log.Fatal", "log.Fatalf", "log.Fatalln":
		return false
	}

	return true
}

// addBlock lists what a block does to the variables, in order.
func (f *function) addBlock(block *cfg.Block) {
	// What a range or select case assigns, it assigns on entry to the body.
	switch s := block.Stmt.(type) {
	case *ast.RangeStmt:
		if block.Kind == cfg.KindRangeBody {
			f.assign(block, []ast.Expr{s.Key, s.Value}, s.Tok, nil)
		}
	case *ast.CommClause:
		if a, ok := s.Comm.(*ast.AssignStmt); ok && block.Kind == cfg.KindSelectCaseBody {
			f.assign(block, a.Lhs, a.Tok, nil)
		}
	}

	for _, n := range block.Nodes {
		f.addNode(block, n)
	}
}

func (f *function) addNode(block *cfg.Block, n ast.Node) {
	switch n := n.(type) {
	case *ast.AssignStmt:
		for _, rhs := range n.Rhs {
			f.use(block, rhs)
		}

		// A select case's assignment is listed before the case is chosen.
		if f.later[n.Lhs[0]] {
			return
		}

		if n.Tok != token.ASSIGN && n.Tok != token.DEFINE {
			f.use(block, n.Lhs[0])
		}

		f.assign(block, n.Lhs, n.Tok, n.Rhs)
	case *ast.IncDecStmt:
		f.use(block, n.X)
		f.assign(block, []ast.Expr{n.X}, n.Tok, nil)
	case *ast.ValueSpec:
		for _, value := range n.Values {
			f.use(block, value)
		}

		if len(n.Values) > 0 {
			for _, name := range n.Names {
				f.assign(block, []ast.Expr{name}, token.VAR, nil)
			}
		}
	case *ast.ReturnStmt:
		for _, result := range n.Results {
			f.use(block, result)
		}

		for _, v := range f.results {
			k := read
			if len(n.Results) > 0 {
				k = write
			}

			f.events[block] = append(f.events[block], event{kind: k, v: v})
		}
	case ast.Expr:
		if !f.later[n] {
			f.use(block, n)
		}
	default:
		f.use(block, n)
	}
}

// assign adds the writes of an assignment to lhs. A target that is not a
// variable only reads.
func (f *function) assign(block *cfg.Block, lhs []ast.Expr, tok token.Token, rhs []ast.Expr) {
	for i, target := range lhs {
		if target == nil {
			continue
		}

		id, ok := ast.Unparen(target).(*ast.Ident)
		if !ok {
			f.use(block, target)

			continue
		}

		v, ok := f.info.ObjectOf(id).(*types.Var)
		if !ok || !f.vars[v] {
			continue
		}

		zero := tok == token.DEFINE && len(rhs) == len(lhs) && isZeroLiteral(f.info, rhs[i])
		f.events[block] = append(f.events[block], event{write, v, id, zero})
	}
}

func isZeroLiteral(info *types.Info, e ast.Expr) bool {
	if conv, ok := e.(*ast.CallExpr); ok && len(conv.Args) == 1 && info.Types[conv.Fun].IsType() {
		e = conv.Args[0]
	}

	switch e := e.(type) {
	case *ast.BasicLit:
		return e.Value == "0" || e.Value == "0.0" || e.Value == `""`
	case *ast.Ident:
		return info.Uses[e] == types.Universe.Lookup("false") || info.Types[e].IsNil()
	}

	return false
}

// use adds the reads and escapes of the variables in n.
func (f *function) use(block *cfg.Block, n ast.Node) {
	add := func(k kind, v *types.Var) {
		if v != nil && f.vars[v] {
			f.events[block] = append(f.events[block], event{kind: k, v: v})
		}
	}

	ast.Inspect(n, func(n ast.Node) bool {
		// A constant expression, len of an array for one, reads nothing.
		if e, ok := n.(ast.Expr); ok && f.info.Types[e].Value != nil {
			f.measure(e)

			return false
		}

		switch n := n.(type) {
		case *ast.Ident:
			v, _ := f.info.Uses[n].(*types.Var)
			add(read, v)
		case *ast.FuncLit:
			ast.Inspect(n.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					v, _ := f.info.Uses[id].(*types.Var)
					add(escape, v)
				}

				return true
			})

			return false
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				add(escape, typeinfo.Holder(f.info, n.X))
			}
		case *ast.SliceExpr:
			if isArray(f.info.TypeOf(n.X)) {
				add(escape, typeinfo.Holder(f.info, n.X))
			}
		case *ast.SelectorExpr:
			if typeinfo.TakesAddress(f.info, n) {
				add(escape, typeinfo.Holder(f.info, n.X))
			}
		}

		return true
	})
}

// measure notes the variables that the constant expression e mentions.
func (f *function) measure(e ast.Expr) {
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if v, ok := f.info.Uses[id].(*types.Var); ok {
				f.measured[v] = true
			}
		}

		return true
	})
}

// needed returns the measured variables that nothing reads, whose declarations
// therefore cannot go.
func (f *function) needed() map[*types.Var]bool {
	needed := maps.Clone(f.measured)

	for _, events := range f.events {
		for _, e := range events {
			if e.kind != write {
				delete(needed, e.v)
			}
		}
	}

	return needed
}

func isArray(t types.Type) bool {
	_, ok := t.Underlying().(*types.Array)

	return ok
}

type position struct {
	block *cfg.Block
	index int
}

// deadStores returns the writes that nothing reads.
func (f *function) deadStores() []Store {
	escaped := f.afterEscapes()
	needed := f.needed()

	var stores []Store

	for _, block := range f.graph.Blocks {
		if !block.Live {
			continue
		}

		for i, e := range f.events[block] {
			if e.name == nil || escaped[position{block, i}] || needed[e.v] && f.info.Defs[e.name] != nil {
				continue
			}

			used, overwritten := false, false

			f.walk(position{block, i}, func(_ position, next event) bool {
				if next.v != e.v {
					return true
				}

				used = used || next.kind != write
				overwritten = overwritten || next.kind == write

				return false
			})

			if !used {
				stores = append(stores, Store{Name: e.name, Overwritten: overwritten, ZeroDefine: e.zero})
			}
		}
	}

	return stores
}

// afterEscapes returns the writes that can follow the escape of their variable.
func (f *function) afterEscapes() map[position]bool {
	after := make(map[position]bool)

	for _, block := range f.graph.Blocks {
		if !block.Live {
			continue
		}

		for i, e := range f.events[block] {
			if e.kind != escape {
				continue
			}

			f.walk(position{block, i}, func(p position, next event) bool {
				if next.v == e.v && next.kind == write {
					after[p] = true
				}

				return true
			})
		}
	}

	return after
}

// walk visits the events that can follow the one at from, going on along a path
// while visit returns true.
func (f *function) walk(from position, visit func(position, event) bool) {
	seen := make(map[*cfg.Block]bool)

	var walkBlock func(block *cfg.Block, start int)

	walkBlock = func(block *cfg.Block, start int) {
		events := f.events[block]
		for i := start; i < len(events); i++ {
			if !visit(position{block, i}, events[i]) {
				return
			}
		}

		for _, next := range block.Succs {
			if !seen[next] {
				seen[next] = true
				walkBlock(next, 0)
			}
		}
	}

	walkBlock(from.block, from.index+1)
}
