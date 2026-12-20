package writeonly

import (
	"fmt"
	"go/ast"
	"go/types"
	"slices"
)

// removal is a span of source that goes, and the variables whose removal takes it.
type removal struct {
	node         ast.Node
	contributors []*types.Var
}

// solution is the set of variables to delete and why each other write-only variable stays.
type solution struct {
	del     map[*types.Var]bool
	why     map[*types.Var]string
	regions []removal // statements that go because everything in them does
}

// goes reports whether st is dropped whole when the variables of del are deleted.
func (st *site) goes(del map[*types.Var]bool) bool {
	if st.reason != "" || st.place != "" {
		return false
	}

	return slices.ContainsFunc(st.elems, func(e elem) bool { return e.v != nil }) &&
		!slices.ContainsFunc(st.elems, func(e elem) bool { return !e.blank && (e.v == nil || !del[e.v]) })
}

// solve finds the variables to delete: the greatest set whose every read
// sits in a statement that goes with them and whose removal leaves the rest
// compiling.
func (s *scan) solve() *solution {
	sol := &solution{del: make(map[*types.Var]bool), why: make(map[*types.Var]string)}

	for _, v := range s.order {
		if r := s.ownReason(v); r != "" {
			sol.why[v] = r
		} else {
			sol.del[v] = true
		}
	}

	for {
		s.settle(sol)

		if !s.demoteForStructure(sol) {
			return sol
		}
	}
}

// ownReason returns why a write to v cannot go whatever else does.
func (s *scan) ownReason(v *types.Var) string {
	for _, st := range s.byVar[v] {
		if st.place != "" {
			return "it is written in " + st.place
		}

		if len(st.elems) == 1 && st.reason != "" {
			return st.reason
		}

		if !slices.ContainsFunc(st.elems, func(e elem) bool { return e.v == v && (e.plain || len(st.elems) == 1) }) {
			return "it is assigned inside parentheses"
		}
	}

	return ""
}

// settle drops from sol.del the variables that something still reads.
func (s *scan) settle(sol *solution) {
	for changed := true; changed; {
		changed = false
		g := s.newGone(sol.del)

		for _, v := range s.order {
			if sol.del[v] && !s.allUses(v, g, nil) {
				delete(sol.del, v)

				changed = true
			}
		}
	}
}

// allUses reports whether every use of v is a write to it, or a read in a
// statement that goes, in the condition of an if that goes, or one that
// selfFeeding accepts.
func (s *scan) allUses(v *types.Var, g *goneSet, selfFeeding func(use, *site) bool) bool {
	for _, u := range s.uses[v] {
		covered := s.targetID[u.id] || slices.ContainsFunc(u.ifs, func(is *ast.IfStmt) bool { return g.stmt(is) }) ||
			slices.ContainsFunc(u.sites, func(st *site) bool { return st.goes(g.del) || selfFeeding != nil && selfFeeding(u, st) })
		if !covered {
			return false
		}
	}

	return true
}

// onlyWrittenToItself is allUses for a variable that stays: its reads in
// the statements that write it, which stay too, feed nothing but the variable.
func (s *scan) onlyWrittenToItself(v *types.Var, g *goneSet) bool {
	return s.allUses(v, g, func(u use, st *site) bool {
		return len(st.elems) == 1 && st.elems[0].v == v && !s.escapes(u.id, st)
	})
}

// escapes reports whether the read id in st can reach anything but the
// statement's own targets: inside a closure, or as an operand of a call.
func (s *scan) escapes(id *ast.Ident, st *site) bool {
	found := false

	ast.Inspect(st.node, func(n ast.Node) bool {
		if n == nil || found || id.Pos() < n.Pos() || id.End() > n.End() {
			return false
		}

		switch n := n.(type) {
		case *ast.FuncLit:
			found = true
		case *ast.CallExpr:
			found = s.callReason(n) != "" || found
		}

		return !found
	})

	return found
}

// goneSet answers which statements go when the variables of del are deleted.
type goneSet struct {
	s    *scan
	del  map[*types.Var]bool
	memo map[ast.Stmt]bool
}

func (s *scan) newGone(del map[*types.Var]bool) *goneSet {
	return &goneSet{s: s, del: del, memo: make(map[ast.Stmt]bool)}
}

// stmt reports whether st goes: a write that does, an if left with nothing
// to run and nothing to evaluate, or a var declaration whose specs all go.
func (g *goneSet) stmt(st ast.Stmt) bool {
	if v, ok := g.memo[st]; ok {
		return v
	}

	v := false

	switch st := st.(type) {
	case *ast.IfStmt:
		v = g.list(st.Body.List) && st.Init == nil && st.Else == nil && !g.s.isElse[st] && g.s.exprReason(st.Cond) == ""
	case *ast.DeclStmt:
		v = g.s.declGone(st, g.del)
	default:
		site := g.s.siteOf[st]
		v = site != nil && site.goes(g.del)
	}

	g.memo[st] = v

	return v
}

// list reports whether a statement list is not empty and everything in it goes.
func (g *goneSet) list(list []ast.Stmt) bool {
	return len(list) > 0 && !slices.ContainsFunc(list, func(st ast.Stmt) bool { return !g.stmt(st) })
}

// demoteForStructure drops variables whose deletion would leave an empty
// if or an unused variable, and reports whether it dropped any. It also
// lists the statements that go whole for sol.regions.
func (s *scan) demoteForStructure(sol *solution) bool {
	g := s.newGone(sol.del)
	sol.regions = nil

	for _, st := range s.ifs {
		if g.stmt(st) {
			sol.regions = append(sol.regions, removal{st, s.contributors(st, sol.del)})
			continue
		}

		if g.list(st.Body.List) && sol.demote(s.contributors(st.Body, sol.del), "removing it would leave an empty if body") {
			return true
		}

		els, _ := st.Else.(*ast.BlockStmt)
		if els != nil && g.list(els.List) && sol.demote(s.contributors(els, sol.del), "removing it would leave an empty else") {
			return true
		}
	}

	seen := make(map[*ast.DeclStmt]bool)

	for _, st := range s.sites {
		if decl := s.declStmtOf(st); decl != nil && len(st.decl.Specs) > 1 && !seen[decl] && g.stmt(decl) {
			seen[decl] = true
			sol.regions = append(sol.regions, removal{decl, s.contributors(decl, sol.del)})
		}
	}

	return s.demoteForUnused(sol)
}

// demote moves vars from the variables to delete to those that stay, and reports whether any moved.
func (sol *solution) demote(vars []*types.Var, why string) bool {
	moved := false

	for _, v := range vars {
		if sol.del[v] {
			delete(sol.del, v)

			sol.why[v] = why
			moved = true
		}
	}

	return moved
}

// demoteForUnused drops the variables whose deleted reads are the only uses of a local variable.
func (s *scan) demoteForUnused(sol *solution) bool {
	ranges := s.deletedRanges(sol)

	for _, g := range s.locals {
		if slices.ContainsFunc(g.vars, func(v *types.Var) bool { return sol.del[v] }) {
			continue
		}

		var counted []*ast.Ident

		for _, v := range g.vars {
			for _, id := range s.usesOf[v] {
				if !s.pureLHS[id] {
					counted = append(counted, id)
				}
			}
		}

		var culprits []*types.Var

		kept := false

		for _, id := range counted {
			by := inRanges(ranges, id)
			kept = kept || len(by) == 0
			culprits = append(culprits, by...)
		}

		if kept || len(counted) == 0 {
			continue
		}

		// The ranges are stale once a variable stays: the caller settles and asks again.
		if sol.demote(culprits, fmt.Sprintf("removing it would leave %s unused", g.vars[0].Name())) {
			return true
		}
	}

	return false
}

// deletedRanges lists the spans that go with sol.del.
func (s *scan) deletedRanges(sol *solution) []removal {
	ranges := slices.Clone(sol.regions)

	for _, st := range s.sites {
		if st.goes(sol.del) {
			ranges = append(ranges, removal{st.node, s.targetsOf(st, sol.del)})

			continue
		}

		for i, e := range st.elems {
			if s.dropped(st, i, sol.del) {
				ranges = append(ranges, removal{st.assign.Rhs[i], []*types.Var{e.v}})
			}
		}
	}

	return ranges
}

func inRanges(ranges []removal, id *ast.Ident) []*types.Var {
	var vars []*types.Var

	for _, r := range ranges {
		if r.node.Pos() <= id.Pos() && id.End() <= r.node.End() {
			vars = append(vars, r.contributors...)
		}
	}

	return vars
}

// targetsOf returns the variables of del that st writes.
func (s *scan) targetsOf(st *site, del map[*types.Var]bool) []*types.Var {
	var vars []*types.Var

	for _, e := range st.elems {
		if e.v != nil && del[e.v] {
			vars = append(vars, e.v)
		}
	}

	return vars
}

// contributors returns the variables of del written by the statements that go inside node.
func (s *scan) contributors(node ast.Node, del map[*types.Var]bool) []*types.Var {
	var vars []*types.Var

	for _, st := range s.sites {
		if node.Pos() <= st.node.Pos() && st.node.End() <= node.End() && st.goes(del) {
			vars = append(vars, s.targetsOf(st, del)...)
		}
	}

	return vars
}

func (s *scan) declStmtOf(st *site) *ast.DeclStmt {
	if st.spec == nil {
		return nil
	}

	return s.declStmts[st.decl]
}

// declGone reports whether every spec of the var declaration goes.
func (s *scan) declGone(d *ast.DeclStmt, del map[*types.Var]bool) bool {
	gd, ok := d.Decl.(*ast.GenDecl)
	if !ok || len(gd.Specs) == 0 {
		return false
	}

	for _, spec := range gd.Specs {
		st := s.siteOf[spec]
		if st == nil || !st.goes(del) {
			return false
		}
	}

	return true
}
