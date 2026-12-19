package writeonly

import (
	"bytes"
	"fmt"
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
			for _, inner := range s.sitesWithin(st.node) {
				l.unionAll(ts[0], s.targetsOf(inner, sol.del))
			}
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

// sitesWithin returns the sites strictly inside node.
func (s *scan) sitesWithin(node ast.Node) []*site {
	var inner []*site

	for _, st := range s.sites {
		if node.Pos() < st.node.Pos() && st.node.End() <= node.End() {
			inner = append(inner, st)
		}
	}

	return inner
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
		pos := s.pass.Fset.PositionFor(s.cands[members[0]].Pos(), false)
		f := fix{group: fmt.Sprintf("%s:%d:%d", pos.Filename, pos.Line, pos.Column), edits: s.groupEdits(sol, l, root)}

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

// tidy widens the deletions of whole lines over the blank lines that they
// would leave behind: below the opening of a block or case clause, above its
// end, and between two deletions. all holds every deletion of the file, as a
// deletion of another group may be widening over the same lines.
func (s *scan) tidy(edits, all []edit) {
	src := s.content
	widenEnd, widenStart := make([]int, len(edits)), make([]int, len(edits))

	for i, e := range edits {
		if e.text != "" || e.start == 0 || src[e.start-1] != '\n' || e.end == 0 || src[e.end-1] != '\n' {
			continue
		}

		if opensBlock(src, chainStart(src, e.start, edits, i)) {
			widenEnd[i] = blankLinesLen(src[e.end:])
		}

		if next, ok := followingDeletion(src, e.end, edits, i); ok {
			widenEnd[i] = max(widenEnd[i], next-e.end)
		}

		if closesBlock(src, chainEnd(src, e.end, edits, i)) {
			n := blankLinesBeforeLen(src[:e.start])
			if n > 0 && !deleted(src, e.start-n, all) {
				widenStart[i] = n
			}
		}
	}

	for i := range edits {
		edits[i].end += widenEnd[i]
		edits[i].start -= widenStart[i]
	}
}

// chainStart returns where the deletions that lead up to pos, with only whitespace between, begin.
func chainStart(src []byte, pos int, edits []edit, self int) int {
	for moved := true; moved; {
		moved = false

		for j, o := range edits {
			if j != self && o.start < pos && o.end <= pos && len(bytes.TrimSpace(src[o.end:pos])) == 0 {
				pos, moved = o.start, true
			}
		}
	}

	return pos
}

// chainEnd returns where the deletions that follow pos, with only whitespace between, end.
func chainEnd(src []byte, pos int, edits []edit, self int) int {
	for moved := true; moved; {
		moved = false

		for j, o := range edits {
			if j != self && o.end > pos && o.start >= pos && len(bytes.TrimSpace(src[pos:o.start])) == 0 {
				pos, moved = o.end, true
			}
		}
	}

	return pos
}

// followingDeletion returns where the next deletion starts when only blank lines lie between.
func followingDeletion(src []byte, pos int, edits []edit, self int) (int, bool) {
	for j, o := range edits {
		if j != self && o.start > pos && len(bytes.TrimSpace(src[pos:o.start])) == 0 && src[o.start-1] == '\n' {
			return o.start, true
		}
	}

	return 0, false
}

// deleted reports whether the text before pos, ignoring whitespace, is the end of a deletion.
func deleted(src []byte, pos int, all []edit) bool {
	return slices.ContainsFunc(all, func(o edit) bool {
		return o.end <= pos && o.start < o.end && len(bytes.TrimSpace(src[o.end:pos])) == 0
	})
}

// opensBlock reports whether the text before pos ends the line that opens a block or a case clause.
func opensBlock(src []byte, pos int) bool {
	head := bytes.TrimRight(src[:pos], " \t\r\n")
	if bytes.HasSuffix(head, []byte("{")) {
		return true
	}

	line := head[bytes.LastIndexByte(head, '\n')+1:]
	line = bytes.TrimSpace(line)

	return bytes.HasSuffix(line, []byte(":")) && (bytes.HasPrefix(line, []byte("case ")) || bytes.Equal(line, []byte("default:")))
}

// closesBlock reports whether the next line at pos closes a block or starts the next case clause.
func closesBlock(src []byte, pos int) bool {
	rest := bytes.TrimLeft(src[pos:], " \t\r\n")

	return bytes.HasPrefix(rest, []byte("}")) || bytes.HasPrefix(rest, []byte("case ")) || bytes.HasPrefix(rest, []byte("default:"))
}

// blankLinesBeforeLen is the length of the blank lines at the end of text, which ends at a line break.
func blankLinesBeforeLen(text []byte) int {
	n := 0

	for len(text)-n-1 >= 0 {
		head := text[:len(text)-n-1]
		start := bytes.LastIndexByte(head, '\n') + 1

		if len(bytes.TrimSpace(head[start:])) != 0 {
			return n
		}

		n += len(head) - start + 1
	}

	return n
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
func (s *scan) blankEdits(st *site, del map[*types.Var]bool) []edit {
	if st.spec != nil && len(st.spec.Values) == 0 {
		return []edit{s.dropNames(st, del)}
	}

	var edits []edit

	for _, e := range st.elems {
		if e.v != nil && del[e.v] {
			start, end := s.offsets(e.id)
			edits = append(edits, edit{start, end, "_"})
		}
	}

	if st.assign != nil && st.assign.Tok == token.DEFINE && !s.declaresOther(st, del) {
		f := s.pass.Fset.File(st.assign.TokPos)
		off := f.Offset(st.assign.TokPos)
		edits = append(edits, edit{off, off + len(":="), "="})
	}

	return edits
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
