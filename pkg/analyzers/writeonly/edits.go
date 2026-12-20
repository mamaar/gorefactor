package writeonly

import (
	"bytes"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// fix is the edits that delete one group of variables together.
type fix struct {
	group string
	edits []analysis.TextEdit
}

// linked is a union-find over variables.
type linked map[*types.Var]*types.Var

func (l linked) find(v *types.Var) *types.Var {
	if l[v] == nil || l[v] == v {
		return v
	}

	l[v] = l.find(l[v])

	return l[v]
}

func (l linked) union(a, b *types.Var) { l[l.find(a)] = l.find(b) }

// groups links the variables that one fix must delete together: those that
// share a statement or a removed block, those a statement that goes cuts out
// along with, and those read by a statement that goes with another.
func (s *scan) groups(sol *solution) linked {
	l := make(linked)

	for _, v := range s.order {
		for _, u := range s.uses[v] {
			for _, st := range u.sites {
				if sol.del[v] && !s.targetID[u.id] && st.goes(sol.del) {
					l.unionAll(v, s.targetsOf(st, sol.del))
				}
			}
		}
	}

	for _, st := range s.sites {
		ts := s.targetsOf(st, sol.del)
		if len(ts) == 0 {
			continue
		}

		l.unionAll(ts[0], ts[1:])

		if st.goes(sol.del) {
			l.unionAll(ts[0], s.contributors(st.node, sol.del))
		}
	}

	for _, r := range sol.regions {
		l.unionAll(r.contributors[0], r.contributors[1:])
	}

	return l
}

func (l linked) unionAll(v *types.Var, others []*types.Var) {
	for _, o := range others {
		l.union(v, o)
	}
}

// fixes returns, for each variable to delete, the edits of its group.
func (s *scan) fixes(sol *solution) map[*types.Var]fix {
	l := s.groups(sol)
	byGroup := make(map[*types.Var][]*types.Var)

	for _, v := range s.order {
		if sol.del[v] {
			byGroup[l.find(v)] = append(byGroup[l.find(v)], v)
		}
	}

	out := make(map[*types.Var]fix)

	for root, members := range byGroup {
		f := fix{group: s.groupName(s.cands[members[0]]), edits: s.groupEdits(sol, l, root)}

		for _, v := range members {
			out[v] = f
		}
	}

	return out
}

// groupEdits returns the edits that delete the group of root, each source span once.
func (s *scan) groupEdits(sol *solution, l linked, root *types.Var) []analysis.TextEdit {
	var edits []edit

	for _, st := range s.sites {
		ts := s.targetsOf(st, sol.del)
		if len(ts) == 0 || l.find(ts[0]) != root {
			continue
		}

		if st.goes(sol.del) {
			edits = append(edits, s.deleteEdit(s.deletedNode(st, sol)))
		} else {
			edits = append(edits, s.blankEdits(st, sol.del)...)
		}
	}

	for _, r := range sol.regions {
		if l.find(r.contributors[0]) == root {
			edits = append(edits, s.deleteEdit(r.node))
		}
	}

	slices.SortFunc(edits, func(a, b edit) int {
		if a.start != b.start {
			return a.start - b.start
		}

		return b.end - a.end
	})

	var kept []edit

	last := edit{end: -1}

	for _, e := range edits {
		if last.text == "" && last.start <= e.start && e.end <= last.end && last.end >= 0 {
			continue
		}

		last = e

		kept = append(kept, e)
	}

	s.tidy(kept, s.allDeletions(sol))

	f := s.pass.Fset.File(s.file.FileStart)
	out := make([]analysis.TextEdit, len(kept))

	for i, e := range kept {
		out[i] = analysis.TextEdit{Pos: f.Pos(e.start), End: f.Pos(e.end), NewText: []byte(e.text)}
	}

	return out
}

// tidy widens each deletion of whole lines over the blank lines below it
// when a blank line lies above, so no double blank line is left. all holds
// every deletion of the file, as the lines above may go with another group.
func (s *scan) tidy(edits, all []edit) {
	for i, e := range edits {
		if e.text == "" && wholeLines(s.content, e) && blankAbove(s.content, e.start, all) {
			edits[i].end += blankLinesLen(s.content[e.end:])
		}
	}
}

func wholeLines(src []byte, e edit) bool {
	return e.start > 0 && src[e.start-1] == '\n' && src[e.end-1] == '\n'
}

// blankAbove reports whether the line above pos is blank, looking past deleted lines.
func blankAbove(src []byte, pos int, all []edit) bool {
	for {
		i := slices.IndexFunc(all, func(o edit) bool { return o.end == pos && o.start < o.end && wholeLines(src, o) })
		if i < 0 {
			break
		}

		pos = all[i].start
	}

	if pos == 0 {
		return false
	}

	above := src[:pos-1]

	return len(bytes.TrimSpace(above[bytes.LastIndexByte(above, '\n')+1:])) == 0
}

// blankLinesLen is the length of the blank lines at the start of text.
func blankLinesLen(text []byte) int {
	n := 0

	for {
		i := bytes.IndexByte(text[n:], '\n')
		if i < 0 || len(bytes.TrimSpace(text[n:n+i])) != 0 {
			return n
		}

		n += i + 1
	}
}

// allDeletions returns the deletions of every group.
func (s *scan) allDeletions(sol *solution) []edit {
	var all []edit

	for _, st := range s.sites {
		if st.goes(sol.del) {
			all = append(all, s.deleteEdit(s.deletedNode(st, sol)))
		}
	}

	for _, r := range sol.regions {
		all = append(all, s.deleteEdit(r.node))
	}

	return all
}

// deletedNode returns what to cut out for a statement that goes: the whole
// declaration when the spec is its only one or all of them go.
func (s *scan) deletedNode(st *site, sol *solution) ast.Node {
	if st.spec == nil {
		return st.node
	}

	decl := s.declStmts[st.decl]
	if len(st.decl.Specs) == 1 || s.declGone(decl, sol.del) {
		return decl
	}

	return st.node
}

type edit struct {
	start, end int
	text       string
}

func (s *scan) offsets(n ast.Node) (int, int) {
	f := s.pass.Fset.File(n.Pos())

	return f.Offset(n.Pos()), f.Offset(n.End())
}

// deleteEdit cuts node out with its line when nothing else shares it, and
// with its own trailing comment.
func (s *scan) deleteEdit(node ast.Node) edit {
	start, end := s.offsets(node)
	src := s.content
	lineStart := bytes.LastIndexByte(src[:start], '\n') + 1

	lineEnd := len(src)
	if i := bytes.IndexByte(src[end:], '\n'); i >= 0 {
		lineEnd = end + i + 1
	}

	if len(bytes.TrimSpace(src[lineStart:start])) == 0 && onlyComment(src[end:lineEnd]) {
		return edit{start: lineStart, end: lineEnd}
	}

	// The statement shares its line: take a separator with it, and the spaces of a block it empties.
	head, tail := bytes.TrimRight(src[:start], " \t"), bytes.TrimLeft(src[end:], " \t")

	switch {
	case bytes.HasSuffix(head, []byte("{")) && bytes.HasPrefix(tail, []byte("}")):
		return edit{start: len(head), end: len(src) - len(tail)}
	case bytes.HasPrefix(tail, []byte(";")):
		return edit{start: start, end: len(src) - len(bytes.TrimLeft(tail[1:], " \t"))}
	case bytes.HasSuffix(head, []byte(";")):
		return edit{start: len(head) - 1, end: end}
	}

	return edit{start: start, end: end}
}

// onlyComment reports whether the rest of a line holds nothing but comments.
func onlyComment(rest []byte) bool {
	t := bytes.TrimSpace(rest)
	t = bytes.TrimSpace(bytes.TrimPrefix(t, []byte(";")))

	switch {
	case len(t) == 0, bytes.HasPrefix(t, []byte("//")):
		return true
	case bytes.HasPrefix(t, []byte("/*")):
		i := bytes.Index(t, []byte("*/"))

		return i >= 0 && onlyComment(t[i+2:])
	}

	return false
}

// blankEdits blanks the deleted variables on the left of a statement that stays.
// A pair whose right side is nil or a constant is dropped instead, as `_ = nil`
// and `_ = 1 << 63` do not compile.
func (s *scan) blankEdits(st *site, del map[*types.Var]bool) []edit {
	if st.spec != nil && len(st.spec.Values) == 0 {
		return []edit{s.dropNames(st, del)}
	}

	var edits []edit

	deleted := func(i int) bool { return st.elems[i].v != nil && del[st.elems[i].v] }

	if a := st.assign; a != nil && len(a.Lhs) == len(a.Rhs) && slices.ContainsFunc(a.Rhs, s.untyped) {
		var lhs, rhs []string

		for i := range a.Lhs {
			switch {
			case deleted(i) && s.untyped(a.Rhs[i]):
				continue
			case deleted(i):
				lhs = append(lhs, "_")
			default:
				lhs = append(lhs, s.source(a.Lhs[i]))
			}

			rhs = append(rhs, s.source(a.Rhs[i]))
		}

		edits = append(edits, s.replaceList(a.Lhs, lhs), s.replaceList(a.Rhs, rhs))
	} else {
		for i, e := range st.elems {
			if deleted(i) {
				start, end := s.offsets(e.id)
				edits = append(edits, edit{start, end, "_"})
			}
		}
	}

	if st.assign != nil && st.assign.Tok == token.DEFINE && !s.declaresOther(st, del) {
		f := s.pass.Fset.File(st.assign.TokPos)
		off := f.Offset(st.assign.TokPos)
		edits = append(edits, edit{off, off + len(":="), "="})
	}

	return edits
}

// untyped reports whether e is nil or a constant.
func (s *scan) untyped(e ast.Expr) bool {
	tv := s.info.Types[e]

	return tv.IsNil() || tv.Value != nil
}

func (s *scan) source(n ast.Node) string {
	start, end := s.offsets(n)

	return string(s.content[start:end])
}

// replaceList rewrites the expressions of list, which are separated by commas, as items.
func (s *scan) replaceList(list []ast.Expr, items []string) edit {
	start, _ := s.offsets(list[0])
	_, end := s.offsets(list[len(list)-1])

	return edit{start, end, strings.Join(items, ", ")}
}

// declaresOther reports whether a := declares a variable that stays.
func (s *scan) declaresOther(st *site, del map[*types.Var]bool) bool {
	for i, l := range st.assign.Lhs {
		id, _ := l.(*ast.Ident)
		if id != nil && id.Name != "_" && s.info.Defs[id] != nil && !(st.elems[i].v != nil && del[st.elems[i].v]) {
			return true
		}
	}

	return false
}

// dropNames rewrites the names of a var spec without values to the ones that stay.
func (s *scan) dropNames(st *site, del map[*types.Var]bool) edit {
	var keep []string

	for i, e := range st.elems {
		if !(e.v != nil && del[e.v]) {
			keep = append(keep, st.spec.Names[i].Name)
		}
	}

	start, _ := s.offsets(st.spec.Names[0])
	_, end := s.offsets(st.spec.Names[len(st.spec.Names)-1])

	return edit{start, end, strings.Join(keep, ", ")}
}
