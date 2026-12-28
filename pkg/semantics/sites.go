package semantics

import (
	"cmp"
	gotypes "go/types"
	"slices"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/callgraph/cha"
	"golang.org/x/tools/go/callgraph/vta"
	"golang.org/x/tools/go/ssa"
)

// Mode is how a call is made.
type Mode string

const (
	ModeCall  Mode = "call"
	ModeDefer Mode = "defer"
	ModeGo    Mode = "go"
)

// CallKind is what a call names its callee by.
type CallKind string

const (
	KindStatic    CallKind = "static"
	KindClosure   CallKind = "closure"
	KindInterface CallKind = "interface"
	KindFuncValue CallKind = "func_value"
	// KindCallback is a function handed to code without a body, which may call it.
	KindCallback CallKind = "callback"
)

// Resolution is how much is known of what a call runs.
type Resolution string

const (
	// Exact calls run this callee whenever they are reached.
	Exact Resolution = "exact"
	// Potential calls may run this callee, or another one.
	Potential Resolution = "potential"
	// Unresolved calls have no known callee.
	Unresolved Resolution = "unresolved"
)

// Basis is where a potential callee is known from.
type Basis string

const (
	// BasisFlow is a value of the callee's receiver type, or the function
	// itself, that flows to the call.
	BasisFlow Basis = "value_flow"
	// BasisImplements is only that the receiver type implements the interface.
	BasisImplements Basis = "implements"
)

// site is a call instruction with what it may run.
type site struct {
	caller     *ssa.Function
	instr      ssa.CallInstruction
	kind       CallKind
	resolution Resolution
	// open is set when the call may run code that is not among the targets.
	open    bool
	targets []target
	through *behind // set on first use
}

type target struct {
	fn         *ssa.Function
	kind       CallKind
	resolution Resolution
	basis      Basis
}

func (s *site) mode() Mode {
	switch s.instr.(type) {
	case *ssa.Go:
		return ModeGo
	case *ssa.Defer:
		return ModeDefer
	}

	return ModeCall
}

// startsGoroutine holds the functions without a body that run the function
// they are given in a goroutine.
var startsGoroutine = map[string]bool{
	"(*sync.WaitGroup).Go":                      true,
	"(*golang.org/x/sync/errgroup.Group).Go":    true,
	"(*golang.org/x/sync/errgroup.Group).TryGo": true,
	"time.AfterFunc":                            true,
}

// modeOf returns how s runs t, one of its targets.
func (s *site) modeOf(t target) Mode {
	callee := s.instr.Common().StaticCallee()
	if t.kind == KindCallback && callee != nil && startsGoroutine[callee.String()] {
		return ModeGo
	}

	return s.mode()
}

// siteGraph holds the call sites of every function.
type siteGraph struct {
	out     map[*ssa.Function][]*site
	byInstr map[ssa.CallInstruction]*site
	// callers holds, by id of the callee, the sites that may run it, wrappers
	// seen through.
	callers map[string][]*site
	// direct holds, by callee, the sites that may run it, those in wrappers too.
	direct map[*ssa.Function][]*site
	// closures holds the places a closure is made, by its function.
	closures map[*ssa.Function][]*ssa.MakeClosure
}

// sites returns the call sites of the program. p.mu must be held.
func (p *Program) sites() *siteGraph {
	if p.graph != nil {
		return p.graph
	}

	all := make(map[*ssa.Function]bool, len(p.funcs))
	for _, fn := range p.funcs {
		all[fn] = true
	}

	implementing := cha.CallGraph(p.ssa.Prog)
	flowing := vta.CallGraph(all, implementing)

	g := &siteGraph{
		out:      make(map[*ssa.Function][]*site),
		byInstr:  make(map[ssa.CallInstruction]*site),
		callers:  make(map[string][]*site),
		direct:   make(map[*ssa.Function][]*site),
		closures: make(map[*ssa.Function][]*ssa.MakeClosure),
	}

	for _, fn := range p.funcs {
		r := resolver{p: p, flowing: calleesBySite(flowing.Nodes[fn]), implementing: implementing.Nodes[fn]}

		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				mc, ok := instr.(*ssa.MakeClosure)
				if ok {
					made := mc.Fn.(*ssa.Function)
					g.closures[made] = append(g.closures[made], mc)
				}

				call, ok := instr.(ssa.CallInstruction)
				if !ok {
					continue
				}

				s := r.resolve(fn, call)
				if s != nil {
					g.out[fn] = append(g.out[fn], s)
					g.byInstr[call] = s
				}
			}
		}
	}

	p.graph = g

	for _, fn := range p.funcs {
		listed := slices.Contains(p.byID[p.ids[fn]], fn)
		if !listed && !isWrapper(fn) {
			continue
		}

		for _, s := range g.out[fn] {
			for _, t := range s.targets {
				g.direct[t.fn] = append(g.direct[t.fn], s)
			}

			if !listed {
				continue
			}

			for _, id := range p.targetIDs(s) {
				g.callers[id] = append(g.callers[id], s)
			}
		}
	}

	return g
}

func (p *Program) targetIDs(s *site) []string {
	var ids []string

	targets, _ := p.seenThrough(s)
	for _, t := range targets {
		ids = append(ids, p.ids[t.fn])
	}

	slices.Sort(ids)

	return slices.Compact(ids)
}

// seenThrough returns the targets of s with each wrapper replaced by what it
// calls, and whether some call has no known callee.
func (p *Program) seenThrough(s *site) (targets []target, unresolved bool) {
	if s.through != nil {
		return s.through.targets, s.through.unresolved
	}

	unresolved = s.resolution == Unresolved
	seen := make(map[*ssa.Function]bool) // wrappers of an interface may call each other
	queue := slices.Clone(s.targets)

	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]

		if seen[t.fn] {
			continue
		}

		seen[t.fn] = true

		if !isWrapper(t.fn) {
			targets = append(targets, t)
			continue
		}

		for _, inner := range p.graph.out[t.fn] {
			unresolved = unresolved || inner.resolution == Unresolved

			for _, it := range inner.targets {
				if t.resolution == Potential {
					it.resolution, it.basis = Potential, cmp.Or(it.basis, t.basis)
				}

				it.kind = t.kind
				queue = append(queue, it)
			}
		}
	}

	// Wrappers that only lead to each other run something not known.
	unresolved = unresolved || len(targets) == 0
	s.through = &behind{targets, unresolved}

	return targets, unresolved
}

// behind is what a site calls, wrappers seen through.
type behind struct {
	targets    []target
	unresolved bool
}

func calleesBySite(n *callgraph.Node) map[ssa.CallInstruction][]*ssa.Function {
	if n == nil {
		return nil
	}

	callees := make(map[ssa.CallInstruction][]*ssa.Function)
	for _, e := range n.Out {
		callees[e.Site] = append(callees[e.Site], e.Callee.Func)
	}

	return callees
}

// resolver finds what the calls of one function run.
type resolver struct {
	p            *Program
	flowing      map[ssa.CallInstruction][]*ssa.Function
	implementing *callgraph.Node
}

// resolve returns the site of call, or nil for a call of a builtin function or
// of the initializer of an imported package.
func (r resolver) resolve(caller *ssa.Function, call ssa.CallInstruction) *site {
	common := call.Common()

	_, builtin := common.Value.(*ssa.Builtin)
	if builtin {
		return nil
	}

	s := &site{caller: caller, instr: call}

	static := common.StaticCallee()

	switch {
	case static != nil:
		if static.Synthetic == "package initializer" {
			return nil
		}

		s.kind, s.resolution = KindStatic, Exact

		_, closure := common.Value.(*ssa.MakeClosure)
		if closure || static.Parent() != nil {
			s.kind = KindClosure
		}

		s.targets = []target{{fn: static, kind: s.kind, resolution: Exact}}
	case common.IsInvoke():
		s.kind = KindInterface
		r.dynamic(s, r.receivers(common))
	default:
		s.kind = KindFuncValue
		r.dynamic(s, functionValues(common.Value))
	}

	if !slices.ContainsFunc(s.targets, func(t target) bool { return len(t.fn.Blocks) > 0 }) {
		r.addCallbacks(s)
	}

	return s
}

// traced is what the definitions of a value inside its function show it to be.
type traced struct {
	fns []*ssa.Function
	// complete is set when nothing else can be behind the value.
	complete bool
}

// dynamic sets the targets of s from what its function shows, or else from the
// values that flow to it, or else from the types that implement the interface.
func (r resolver) dynamic(s *site, local traced) {
	add := func(fns []*ssa.Function, resolution Resolution, basis Basis) {
		s.resolution = resolution
		for _, fn := range r.p.ordered(fns) {
			s.targets = append(s.targets, target{fn: fn, kind: s.kind, resolution: resolution, basis: basis})
		}
	}

	flowing := r.flowing[s.instr]
	implementing := r.implementations(s)

	switch {
	case local.complete && len(local.fns) == 1:
		add(local.fns, Exact, "")
	case local.complete && len(local.fns) > 1:
		add(local.fns, Potential, BasisFlow)
	case len(flowing) > 0:
		s.open = true

		add(flowing, Potential, BasisFlow)
	case len(implementing) > 0:
		s.open = true

		add(implementing, Potential, BasisImplements)
	default:
		s.open = true
		s.resolution = Unresolved
	}
}

// implementations returns the methods an interface call may run going by method
// sets alone. The functions of the same signature are no evidence for a call
// through a function value.
func (r resolver) implementations(s *site) []*ssa.Function {
	if s.kind != KindInterface || r.implementing == nil {
		return nil
	}

	var fns []*ssa.Function

	for _, e := range r.implementing.Out {
		if e.Site == s.instr {
			fns = append(fns, e.Callee.Func)
		}
	}

	return fns
}

// ordered returns fns without duplicates, in the order of the program.
func (p *Program) ordered(fns []*ssa.Function) []*ssa.Function {
	fns = slices.Clone(fns)
	slices.SortFunc(fns, func(a, b *ssa.Function) int { return cmp.Compare(p.orderOf(a), p.orderOf(b)) })

	return slices.Compact(fns)
}

// idFor returns the id of fn, which may be a wrapper made after the functions
// were listed.
func (p *Program) idFor(fn *ssa.Function) string {
	id, ok := p.ids[fn]
	if !ok {
		id = p.idOf(fn)
		p.ids[fn] = id
	}

	return id
}

// receivers returns the methods common runs going by the conversions to an
// interface that its receiver comes from.
func (r resolver) receivers(common *ssa.CallCommon) traced {
	out := traced{complete: true}

	sources, complete := definitions(common.Value)
	if !complete {
		return traced{}
	}

	for _, v := range sources {
		mi, ok := v.(*ssa.MakeInterface)
		if !ok || isParameterized(mi.X.Type()) {
			return traced{}
		}

		fn := r.p.ssa.Prog.LookupMethod(mi.X.Type(), common.Method.Pkg(), common.Method.Name())
		if fn == nil {
			return traced{}
		}

		out.fns = append(out.fns, fn)
	}

	out.fns = r.p.ordered(out.fns)

	return out
}

func isParameterized(t gotypes.Type) bool {
	ptr, ok := gotypes.Unalias(t).(*gotypes.Pointer)
	if ok {
		t = ptr.Elem()
	}

	_, param := gotypes.Unalias(t).(*gotypes.TypeParam)

	return param
}

// functionValues returns the functions v is, going by its definitions.
func functionValues(v ssa.Value) traced {
	out := traced{complete: true}

	sources, complete := definitions(v)
	out.complete = complete

	for _, src := range sources {
		switch src := src.(type) {
		case *ssa.Function:
			out.fns = append(out.fns, src)
		case *ssa.MakeClosure:
			out.fns = append(out.fns, src.Fn.(*ssa.Function))
		default:
			out.complete = false
		}
	}

	return out
}

// definitions follows v through phis and conversions that keep the value. nil
// constants are left out, as calling one runs nothing. complete is false when
// all there is to v is nil.
func definitions(v ssa.Value) (sources []ssa.Value, complete bool) {
	seen := make(map[ssa.Value]bool)

	var walk func(v ssa.Value)

	walk = func(v ssa.Value) {
		if seen[v] {
			return
		}

		seen[v] = true

		switch v := v.(type) {
		case *ssa.Phi:
			for _, e := range v.Edges {
				walk(e)
			}
		case *ssa.ChangeInterface:
			walk(v.X)
		case *ssa.ChangeType:
			walk(v.X)
		case *ssa.Const:
		default:
			sources = append(sources, v)
		}
	}
	walk(v)

	return sources, len(sources) > 0
}

// addCallbacks adds the functions s hands to code without a body.
func (r resolver) addCallbacks(s *site) {
	var fns []*ssa.Function

	for _, arg := range s.instr.Common().Args {
		_, ok := arg.Type().Underlying().(*gotypes.Signature)
		if ok {
			fns = append(fns, functionValues(arg).fns...)
		}
	}

	for _, fn := range r.p.ordered(fns) {
		s.targets = append(s.targets, target{fn: fn, kind: KindCallback, resolution: Potential, basis: BasisFlow})
	}
}
