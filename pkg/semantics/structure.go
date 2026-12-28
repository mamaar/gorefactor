package semantics

import (
	"cmp"
	"context"
	"slices"

	"golang.org/x/tools/go/ssa"
)

// calleesOf returns the ids of the functions id may call, sorted.
func (p *Program) calleesOf(id string) []string {
	var out []string

	for _, fn := range p.byID[id] {
		for _, s := range p.graph.out[fn] {
			out = append(out, p.targetIDs(s)...)
		}
	}

	slices.Sort(out)

	return slices.Compact(out)
}

func (p *Program) callCounts(id string) CallCounts {
	p.sites()

	direct := p.calleesOf(id)
	counts := CallCounts{Direct: len(direct), MaxDepth: p.depths()[id], RecursiveWith: p.recursiveWith(id)}

	seen := make(map[string]bool)
	queue := direct

	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]

		if seen[next] {
			continue
		}

		seen[next] = true
		queue = append(queue, p.calleesOf(next)...)
	}

	counts.Transitive = len(seen)

	return counts
}

// recursiveWith returns the ids of the recursive group of id, itself included.
func (p *Program) recursiveWith(id string) []string {
	var out []string

	for _, g := range p.callGroups() {
		if g.recursive && slices.ContainsFunc(g.fns, func(fn *ssa.Function) bool { return p.ids[fn] == id }) {
			out = append(out, p.idsOf(g.fns)...)
		}
	}

	slices.Sort(out)

	return slices.Compact(out)
}

// idsOf returns the ids of fns without wrappers, sorted.
func (p *Program) idsOf(fns []*ssa.Function) []string {
	var out []string

	for _, fn := range fns {
		if !isWrapper(fn) {
			out = append(out, p.ids[fn])
		}
	}

	slices.Sort(out)

	return slices.Compact(out)
}

// depths returns, by id, the longest chain of calls below each function.
func (p *Program) depths() map[string]int {
	if p.depthOf != nil {
		return p.depthOf
	}

	p.depthOf = make(map[string]int)
	groups := p.callGroups()
	below := make(map[*ssa.Function]int)

	for _, g := range groups {
		deepest := 0

		for _, fn := range g.fns {
			for _, s := range p.graph.out[fn] {
				for _, t := range s.targets {
					if slices.Contains(g.fns, t.fn) {
						deepest = max(deepest, 1)
						continue
					}

					step := 1
					if isWrapper(t.fn) {
						step = 0
					}

					deepest = max(deepest, below[t.fn]+step)
				}
			}
		}

		for _, fn := range g.fns {
			below[fn] = deepest
			p.depthOf[p.ids[fn]] = max(p.depthOf[p.ids[fn]], deepest)
		}
	}

	return p.depthOf
}

// StructureQuery asks for the shape of the calls of the workspace.
type StructureQuery struct {
	Scope []string // as in CallGraphQuery; what is outside is only counted
	Limit int      // most functions and re-entries to return, 0 for all
}

// CallStructure holds measures of the call graph. Potential callees count;
// calls to unknown code do not, beyond the first function outside.
type CallStructure struct {
	// Functions holds those of the scope, the ones that reach most first.
	Functions []FunctionCalls `json:"functions"`
	// Recursive holds the groups of functions that call each other.
	Recursive    [][]string    `json:"recursive,omitempty"`
	PackageCalls []PackageCall `json:"package_calls,omitempty"`
	// Reentries holds the ways a package calls another that calls it back.
	Reentries []Reentry `json:"reentries,omitempty"`
	Truncated bool      `json:"truncated,omitempty"`
}

// FunctionCalls measures the calls below and above one function.
type FunctionCalls struct {
	ID string `json:"id"`
	Position
	CallCounts
	Callers int `json:"callers"`
}

// PackageCall counts the calls from one package to another.
type PackageCall struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Exact counts the call sites with one known callee, and Potential the
	// other pairs of a site and a callee.
	Exact     int `json:"exact"`
	Potential int `json:"potential"`
}

// Reentry is the shortest chain of calls by which From leaves Package through
// a package and gets back.
type Reentry struct {
	Package   string      `json:"package"`
	Through   string      `json:"through"`
	From      string      `json:"from"`
	Chain     []ChainCall `json:"chain"`
	Certainty Certainty   `json:"certainty"`
}

// CallStructure measures the calls of the functions in scope.
func (p *Program) CallStructure(ctx context.Context, q StructureQuery) (_ *CallStructure, err error) {
	p.lock(ctx)
	defer p.unlock(&err)

	err = p.checkScope(q.Scope)
	if err != nil {
		return nil, err
	}

	g := p.edges()
	out := &CallStructure{Functions: []FunctionCalls{}}

	for _, id := range g.ids {
		fn := p.byID[id][0]
		if !p.isInside(fn) || !p.hasBody(id) || !inScope(q.Scope, packageOf(fn)) || isInitializer(fn) && len(g.out[id]) == 0 {
			continue
		}

		out.Functions = append(out.Functions, FunctionCalls{
			ID: id, Position: p.position(fn.Pos()),
			Direct: len(g.out[id]), Transitive: g.reach(id), MaxDepth: p.depths()[id],
			Callers: g.callers[id],
		})
	}

	slices.SortFunc(out.Functions, func(a, b FunctionCalls) int {
		return cmp.Or(cmp.Compare(b.Transitive, a.Transitive), cmp.Compare(b.Direct, a.Direct), cmp.Compare(a.ID, b.ID))
	})

	for _, group := range p.callGroups() {
		if !group.recursive || !inScope(q.Scope, packageOf(group.fns[0])) {
			continue
		}

		ids := p.idsOf(group.fns)
		if len(ids) > 0 {
			out.Recursive = append(out.Recursive, ids)
		}
	}

	slices.SortFunc(out.Recursive, slices.Compare)
	out.PackageCalls = p.packageCalls(g, q.Scope)
	out.Reentries = p.reentries(g, q.Scope)

	if q.Limit > 0 {
		out.Truncated = len(out.Functions) > q.Limit || len(out.Reentries) > q.Limit
		out.Functions = out.Functions[:min(q.Limit, len(out.Functions))]
		out.Reentries = out.Reentries[:min(q.Limit, len(out.Reentries))]
	}

	return out, nil
}

// edgeGraph is the call graph by id.
type edgeGraph struct {
	ids     []string // sorted
	out     map[string][]edge
	callers map[string]int
}

// edge holds the first site of a caller that may run callee, an exact one
// before others.
type edge struct {
	callee    string
	at        *site
	exact     int
	potential int
}

func (p *Program) edges() *edgeGraph {
	g := &edgeGraph{out: make(map[string][]edge), callers: make(map[string]int)}

	p.sites()

	for id, fns := range p.byID {
		g.ids = append(g.ids, id)

		index := make(map[string]int)

		for _, fn := range fns {
			if isWrapper(fn) {
				continue
			}

			for _, s := range p.graph.out[fn] {
				targets, _ := p.seenThrough(s)
				for _, t := range targets {
					callee := p.ids[t.fn]

					i, ok := index[callee]
					if !ok {
						i = len(g.out[id])
						index[callee] = i
						g.out[id] = append(g.out[id], edge{callee: callee, at: s})
						g.callers[callee]++
					}

					e := &g.out[id][i]
					if t.resolution != Exact {
						e.potential++
						continue
					}

					if e.exact == 0 {
						e.at = s
					}

					e.exact++
				}
			}
		}

		slices.SortFunc(g.out[id], func(a, b edge) int { return cmp.Compare(a.callee, b.callee) })
	}

	slices.Sort(g.ids)

	return g
}

// reach counts the functions id gets to.
func (g *edgeGraph) reach(id string) int {
	seen := make(map[string]bool)
	stack := []string{id}

	for len(stack) > 0 {
		next := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		for _, e := range g.out[next] {
			if !seen[e.callee] {
				seen[e.callee] = true
				stack = append(stack, e.callee)
			}
		}
	}

	return len(seen)
}

func (p *Program) packageCalls(g *edgeGraph, scope []string) []PackageCall {
	type pair struct{ from, to string }

	counts := make(map[pair]*PackageCall)

	for _, id := range g.ids {
		from := packageOf(p.byID[id][0])
		if !p.isInside(p.byID[id][0]) || !inScope(scope, from) {
			continue
		}

		for _, e := range g.out[id] {
			to := packageOf(p.byID[e.callee][0])
			if to == from {
				continue
			}

			c := counts[pair{from, to}]
			if c == nil {
				c = &PackageCall{From: from, To: to}
				counts[pair{from, to}] = c
			}

			c.Exact += e.exact
			c.Potential += e.potential
		}
	}

	out := make([]PackageCall, 0, len(counts))
	for _, c := range counts {
		out = append(out, *c)
	}

	slices.SortFunc(out, func(a, b PackageCall) int { return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To)) })

	return out
}

// reentries finds, for each pair of a package and one it calls, the shortest
// chain of calls back into the first.
func (p *Program) reentries(g *edgeGraph, scope []string) []Reentry {
	type pair struct{ from, through string }

	best := make(map[pair]Reentry)

	for _, id := range g.ids {
		home := packageOf(p.byID[id][0])
		if !p.isInside(p.byID[id][0]) || !inScope(scope, home) {
			continue
		}

		for _, e := range g.out[id] {
			through := packageOf(p.byID[e.callee][0])
			if through == home {
				continue
			}

			have, known := best[pair{home, through}]
			most := maxReentry

			if known {
				most = len(have.Chain) - 1
			}

			chain := p.wayBack(g, e, home, most)
			if chain == nil {
				continue
			}

			found := Reentry{Package: home, Through: through, From: id, Certainty: Proven}
			for _, step := range chain {
				found.Chain = append(found.Chain, ChainCall{Callee: step.callee, Position: p.position(positionOf(step.at.instr))})

				if step.exact == 0 {
					found.Certainty = Possible
				}
			}

			best[pair{home, through}] = found
		}
	}

	out := make([]Reentry, 0, len(best))
	for _, r := range best {
		out = append(out, r)
	}

	slices.SortFunc(out, func(a, b Reentry) int {
		return cmp.Or(cmp.Compare(a.Package, b.Package), cmp.Compare(a.Through, b.Through))
	})

	return out
}

// maxReentry bounds the calls of the chains back to a package.
const maxReentry = 6

// wayBack returns the shortest chain of at most most calls that starts with
// first and ends in package home, or nil.
func (p *Program) wayBack(g *edgeGraph, first edge, home string, most int) []edge {
	type visit struct {
		edge
		from int
	}

	visits := []visit{{first, -1}}
	seen := map[string]bool{first.callee: true}

	for start, depth := 0, 2; depth <= most && start < len(visits); depth++ {
		end := len(visits)

		for i := start; i < end; i++ {
			for _, e := range g.out[visits[i].callee] {
				if seen[e.callee] {
					continue
				}

				seen[e.callee] = true
				visits = append(visits, visit{e, i})

				if packageOf(p.byID[e.callee][0]) != home {
					continue
				}

				var chain []edge
				for at := len(visits) - 1; at >= 0; at = visits[at].from {
					chain = append(chain, visits[at].edge)
				}

				slices.Reverse(chain)

				return chain
			}
		}

		start = end
	}

	return nil
}
