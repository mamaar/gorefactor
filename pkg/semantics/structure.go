package semantics

import (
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
		if !g.recursive || !slices.ContainsFunc(g.fns, func(fn *ssa.Function) bool { return p.ids[fn] == id }) {
			continue
		}

		for _, fn := range g.fns {
			if !isWrapper(fn) {
				out = append(out, p.ids[fn])
			}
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
