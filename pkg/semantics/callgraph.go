package semantics

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	pathpkg "path"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// Direction is which way a call graph is followed.
type Direction string

const (
	Callers Direction = "callers"
	Callees Direction = "callees"
)

// CallGraphQuery selects the calls [Program.CallGraph] returns.
type CallGraphQuery struct {
	Symbol    string // an id, or a function, Type.Method or method name
	Package   string // import path declaring Symbol; empty for any
	Direction Direction
	Depth     int // calls to follow from Symbol
	// Scope holds the import paths whose functions are followed, all when
	// empty; "path/..." includes the packages below. Others are listed where a
	// call reaches them.
	Scope []string
	Limit int // most calls to return, 0 for all
}

// CallGraph is a part of the static call graph. A call in it is written in the
// source; whether it ever runs is not known.
type CallGraph struct {
	Function  string     `json:"function"`
	Functions []Function `json:"functions"`
	Calls     []Call     `json:"calls"`
	// Unresolved lists the calls of the functions followed for which no callee is known.
	Unresolved []UnresolvedCall `json:"unresolved,omitempty"`
	// Truncated is set when the limit cut off calls.
	Truncated bool `json:"truncated,omitempty"`
}

// Function is a function of a call graph.
type Function struct {
	ID string `json:"id"`
	Position
	// Depth is how many calls away from the function asked about it is.
	Depth int `json:"depth"`
	// External is set for a function without a body to analyse.
	External bool `json:"external,omitempty"`
}

// Call is a caller and a callee with the places the call is written.
type Call struct {
	Caller string     `json:"caller"`
	Callee string     `json:"callee"`
	Sites  []CallSite `json:"sites"`
}

// CallSite is a place that makes a call.
type CallSite struct {
	Position
	Mode       Mode       `json:"mode"`
	Kind       CallKind   `json:"kind"`
	Resolution Resolution `json:"resolution"`
	// Basis is where a potential callee is known from.
	Basis Basis `json:"basis,omitempty"`
	// Open is set when the call may also run code that is not listed.
	Open bool `json:"open,omitempty"`
}

// UnresolvedCall is a call without a known callee.
type UnresolvedCall struct {
	Caller string   `json:"caller"`
	Callee string   `json:"callee"` // what the call names: an interface method or a function type
	Site   CallSite `json:"site"`
}

// CallGraph returns the calls made or received by a function, followed
// breadth-first.
func (p *Program) CallGraph(ctx context.Context, q CallGraphQuery) (_ *CallGraph, err error) {
	if q.Direction != Callers && q.Direction != Callees {
		return nil, fmt.Errorf("direction must be %s or %s, not %q", Callers, Callees, q.Direction)
	}

	if q.Depth < 1 {
		return nil, errors.New("depth must be positive")
	}

	p.lock(ctx)
	defer p.unlock(&err)

	err = p.checkScope(q.Scope)
	if err != nil {
		return nil, err
	}

	root, err := p.resolve(q.Symbol, q.Package)
	if err != nil {
		return nil, err
	}

	p.sites()

	w := &callWalk{p: p, out: &CallGraph{Function: root, Functions: []Function{}, Calls: []Call{}}, seen: map[string]bool{root: true}}
	w.out.Functions = append(w.out.Functions, p.function(root, 0))

	level := []string{root}
	for depth := 1; depth <= q.Depth && len(level) > 0; depth++ {
		var next []string

		for _, id := range level {
			if id != root && !inScope(q.Scope, packageOf(p.byID[id][0])) {
				continue
			}

			next = append(next, w.expand(id, q)...)
		}

		level = w.enter(next, depth)
	}

	slices.SortFunc(w.out.Unresolved, func(a, b UnresolvedCall) int {
		return cmp.Or(cmp.Compare(a.Caller, b.Caller), comparePositions(a.Site.Position, b.Site.Position))
	})
	w.out.Unresolved = slices.Compact(w.out.Unresolved)

	return w.out, nil
}

// inScope reports whether pkg is among the packages scope names.
func inScope(scope []string, pkg string) bool {
	if len(scope) == 0 {
		return true
	}

	pkg = strings.TrimSuffix(pkg, "_test")

	return slices.ContainsFunc(scope, func(s string) bool {
		root, below := strings.CutSuffix(s, "/...")
		return pkg == root || below && strings.HasPrefix(pkg, pathpkg.Clean(root)+"/")
	})
}

// checkScope refuses a scope that holds no function because it is misspelled.
func (p *Program) checkScope(scope []string) error {
	for _, s := range scope {
		matches := func(pkg string) bool { return inScope([]string{s}, pkg) }
		if !slices.ContainsFunc(slices.Collect(maps.Keys(p.inside)), matches) {
			return notInWorkspace("no package of the workspace matches %s", s)
		}
	}

	return nil
}

type callWalk struct {
	p    *Program
	out  *CallGraph
	seen map[string]bool
}

// enter lists the functions of ids not seen before and returns them.
func (w *callWalk) enter(ids []string, depth int) []string {
	slices.Sort(ids)

	var fresh []string

	for _, id := range slices.Compact(ids) {
		if w.seen[id] {
			continue
		}

		w.seen[id] = true
		fresh = append(fresh, id)
		w.out.Functions = append(w.out.Functions, w.p.function(id, depth))
	}

	return fresh
}

// expand adds the calls of id and returns the functions at their other end.
func (w *callWalk) expand(id string, q CallGraphQuery) []string {
	found := make(map[string][]CallSite) // by the function at the other end

	if q.Direction == Callers {
		for _, s := range w.p.graph.callers[id] {
			caller := w.p.ids[s.caller]

			targets, _ := w.p.seenThrough(s)
			for _, t := range targets {
				if w.p.ids[t.fn] == id {
					found[caller] = append(found[caller], w.p.callSite(s, t))
				}
			}
		}
	} else {
		w.callees(id, found)
	}

	var next []string

	for _, other := range slices.Sorted(maps.Keys(found)) {
		if q.Limit > 0 && len(w.out.Calls) == q.Limit {
			w.out.Truncated = true
			return next
		}

		sites := found[other]
		slices.SortFunc(sites, func(a, b CallSite) int {
			return cmp.Or(comparePositions(a.Position, b.Position), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Resolution, b.Resolution), cmp.Compare(a.Basis, b.Basis))
		})

		call := Call{Caller: id, Callee: other, Sites: slices.Compact(sites)}
		if q.Direction == Callers {
			call.Caller, call.Callee = other, id
		}

		w.out.Calls = append(w.out.Calls, call)
		next = append(next, other)
	}

	return next
}

func (w *callWalk) callees(id string, found map[string][]CallSite) {
	for _, fn := range w.p.byID[id] {
		for _, s := range w.p.graph.out[fn] {
			targets, unresolved := w.p.seenThrough(s)
			for _, t := range targets {
				callee := w.p.ids[t.fn]
				found[callee] = append(found[callee], w.p.callSite(s, t))
			}

			if unresolved {
				w.out.Unresolved = append(w.out.Unresolved, UnresolvedCall{Caller: id, Callee: calledName(s), Site: w.p.callSite(s, target{kind: s.kind, resolution: Unresolved})})
			}
		}
	}
}

// calledName describes what a call without a known callee names.
func calledName(s *site) string {
	common := s.instr.Common()
	if common.IsInvoke() {
		return common.Method.FullName()
	}

	return common.Value.Type().String()
}

func (p *Program) callSite(s *site, t target) CallSite {
	if t.resolution == Exact && !p.callInAll(s, t) {
		t.resolution, t.basis = Potential, BasisFlow
	}

	return CallSite{
		Position:   p.position(s.instr.Common().Pos()),
		Mode:       s.modeOf(t),
		Kind:       t.kind,
		Resolution: t.resolution,
		Basis:      t.basis,
		Open:       s.open && t.resolution != Exact,
	}
}

// callInAll reports whether every instance of the function s is in calls t there.
func (p *Program) callInAll(s *site, t target) bool {
	at := p.position(s.instr.Common().Pos())

	return !slices.ContainsFunc(p.byID[p.ids[s.caller]], func(fn *ssa.Function) bool {
		return slices.ContainsFunc(p.graph.out[fn], func(other *site) bool {
			return p.position(other.instr.Common().Pos()) == at && !slices.Contains(p.targetIDs(other), p.ids[t.fn])
		})
	})
}

func (p *Program) function(id string, depth int) Function {
	fn := p.byID[id][0]
	return Function{ID: id, Position: p.position(fn.Pos()), Depth: depth, External: !p.hasBody(id)}
}

func (p *Program) hasBody(id string) bool {
	return slices.ContainsFunc(p.byID[id], func(fn *ssa.Function) bool { return len(fn.Blocks) > 0 })
}
