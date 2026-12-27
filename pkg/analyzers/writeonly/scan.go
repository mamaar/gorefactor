package writeonly

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
)

// site is one statement (or var spec) that writes candidate variables.
type site struct {
	node   ast.Node // the AssignStmt, IncDecStmt, ExprStmt or ValueSpec
	elems  []elem
	reason string // why the statement cannot be dropped whole, "" if it can
	place  string // why the statement cannot be touched where it stands, "" if it can
	assign *ast.AssignStmt
	spec   *ast.ValueSpec
	decl   *ast.GenDecl
}

// elem is one left-hand side of a site: a candidate (v), the blank
// identifier, or anything else (neither).
type elem struct {
	v     *types.Var
	id    *ast.Ident // the candidate's identifier, the root of a composite target
	plain bool       // the whole left-hand side is id
	blank bool
}

// use is an identifier that refers to a candidate, with the sites around it.
type use struct {
	id    *ast.Ident
	sites []*site
	ifs   []*ast.IfStmt // the ifs whose condition holds the use
}

// group is a set of local variables the compiler judges unused together.
type group struct {
	vars []*types.Var
}

// scan holds what the analysis of one file needs.
type scan struct {
	*prog
	file    *ast.File
	content []byte

	optedOut      []*types.Var // left out of cands by //nolint
	judgeOptedOut bool         // keep them in cands instead

	bad        map[*types.Var]bool // a local given a value something else may hold
	badElem    map[*types.Var]bool // a map given a slice element that something else may hold
	selfAppend map[*ast.CallExpr]bool
	cands      map[*types.Var]*ast.Ident
	order      []*types.Var
	pureLHS    map[*ast.Ident]bool
	isElse     map[*ast.IfStmt]bool
	ifs        []*ast.IfStmt
	locals     []group
	declStmts  map[*ast.GenDecl]*ast.DeclStmt

	sites    []*site
	siteOf   map[ast.Node]*site
	byVar    map[*types.Var][]*site
	targetID map[*ast.Ident]bool
	uses     map[*types.Var][]use
}

// fresh reports whether a local v is only ever given values nothing else can reach.
func (s *scan) fresh(v *types.Var) bool { return !s.bad[v] }

func (s *scan) cand(id *ast.Ident) *types.Var {
	if id == nil {
		return nil
	}

	v, _ := s.objOf(id).(*types.Var)
	if s.cands[v] == nil {
		return nil
	}

	return v
}

func (s *scan) objOf(id *ast.Ident) types.Object {
	if obj := s.info.Defs[id]; obj != nil {
		return obj
	}

	return s.info.Uses[id]
}

// parentOf returns the nodes above the node being visited: the closest first.
func parentOf(stack []ast.Node, up int) ast.Node {
	if len(stack) < up {
		return nil
	}

	return stack[len(stack)-up]
}

// collect finds the candidates, which values each variable is given, and
// what the compiler counts as using a variable.
func (s *scan) collect() {
	ast.Inspect(s.file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			s.collectAssign(n)
		case *ast.RangeStmt:
			for _, e := range []ast.Expr{n.Key, n.Value} {
				id, _ := e.(*ast.Ident)
				if id == nil {
					continue
				}

				if n.Tok == token.DEFINE {
					s.addLocal(id)
				} else {
					s.pureLHS[id] = true
				}
			}
		case *ast.TypeSwitchStmt:
			s.collectTypeSwitch(n)
		case *ast.DeclStmt:
			gd, _ := n.Decl.(*ast.GenDecl)
			if gd == nil || gd.Tok != token.VAR {
				break
			}

			s.declStmts[gd] = n

			for _, spec := range gd.Specs {
				s.collectSpec(spec.(*ast.ValueSpec))
			}
		case *ast.IfStmt:
			if e, ok := n.Else.(*ast.IfStmt); ok {
				s.isElse[e] = true
			}

			s.ifs = append(s.ifs, n)
		}

		return true
	})
}

func (s *scan) collectAssign(a *ast.AssignStmt) {
	plain := a.Tok == token.ASSIGN || a.Tok == token.DEFINE

	for i, l := range a.Lhs {
		var rhs ast.Expr
		if len(a.Rhs) == len(a.Lhs) {
			rhs = a.Rhs[i]
		}

		if ix, ok := l.(*ast.IndexExpr); ok && a.Tok == token.ASSIGN {
			s.givenElem(ix, rhs)
		}

		id, _ := l.(*ast.Ident)
		if p, _ := ast.Unparen(l).(*ast.Ident); p != nil && plain {
			s.pureLHS[p] = true
		}

		if id == nil || id.Name == "_" {
			continue
		}

		v, _ := s.objOf(id).(*types.Var)
		if v == nil {
			continue
		}

		if plain {
			s.given(v, id, rhs)
		}

		if a.Tok == token.DEFINE && s.info.Defs[id] != nil {
			s.addLocal(id)
			s.addCand(v, id)
		}
	}
}

func (s *scan) collectSpec(spec *ast.ValueSpec) {
	for i, id := range spec.Names {
		v, _ := s.info.Defs[id].(*types.Var)
		if id.Name == "_" || v == nil {
			continue
		}

		var rhs ast.Expr

		switch {
		case len(spec.Values) == len(spec.Names):
			rhs = spec.Values[i]
		case len(spec.Values) == 0:
			rhs = nilLiteral // the zero value: usable as a slice, a panic for a map
		}

		s.given(v, id, rhs)
		s.addLocal(id)
		s.addCand(v, id)
	}
}

// nilLiteral stands for a variable's zero value in given.
var nilLiteral = ast.NewIdent("nil")

func (s *scan) collectTypeSwitch(n *ast.TypeSwitchStmt) {
	as, _ := n.Assign.(*ast.AssignStmt)
	if as == nil || as.Tok != token.DEFINE || n.Body == nil {
		return
	}

	var g group

	for _, clause := range n.Body.List {
		if v, ok := s.info.Implicits[clause].(*types.Var); ok {
			g.vars = append(g.vars, v)
		}
	}

	if len(g.vars) > 0 {
		s.locals = append(s.locals, g)
	}
}

func (s *scan) addLocal(id *ast.Ident) {
	if v, ok := s.info.Defs[id].(*types.Var); ok && id.Name != "_" {
		s.locals = append(s.locals, group{vars: []*types.Var{v}})
	}
}

func (s *scan) addCand(v *types.Var, id *ast.Ident) {
	if s.cands[v] != nil {
		return
	}

	if !s.judgeOptedOut && s.mentioned(v, id, suppress.Covered) {
		s.optedOut = append(s.optedOut, v)
		return
	}

	s.cands[v] = id
	s.order = append(s.order, v)
}

// given records that v, written as self, is assigned rhs (nil if unknown).
func (s *scan) given(v *types.Var, self, rhs ast.Expr) {
	if rhs == nil || !s.freshValue(v, self, rhs) {
		s.bad[v] = true
	}
}

// freshValue reports whether rhs is a value of v that nothing else can reach.
func (s *scan) freshValue(v *types.Var, self, rhs ast.Expr) bool {
	switch t := v.Type().Underlying().(type) {
	case *types.Slice:
		return s.freshSlice(self, rhs)
	case *types.Map:
		lit, isLit := ast.Unparen(rhs).(*ast.CompositeLit)
		if isLit && len(lit.Elts) > 0 && isSlice(t.Elem()) {
			s.badElem[v] = true
		}

		call, _ := ast.Unparen(rhs).(*ast.CallExpr)

		return isLit || call != nil && typeinfo.IsBuiltin(s.info, call, "make")
	}

	return false
}

// givenElem records the slice assigned to an element of a map.
func (s *scan) givenElem(ix *ast.IndexExpr, rhs ast.Expr) {
	id, _ := ast.Unparen(ix.X).(*ast.Ident)

	v, _ := s.objOf(id).(*types.Var)
	if v == nil || !isMapType(v.Type()) || !isSlice(v.Type().Underlying().(*types.Map).Elem()) {
		return
	}

	if rhs == nil || !s.freshSlice(ix, rhs) {
		s.badElem[v] = true
	}
}

// freshSlice reports whether rhs is a slice nothing else holds: a new one, or the slice self extended.
func (s *scan) freshSlice(self, rhs ast.Expr) bool {
	call, _ := ast.Unparen(rhs).(*ast.CallExpr)

	return s.newSlice(rhs) || call != nil && s.isSelfAppend(self, call)
}

// newSlice reports whether e is a literal, nil or a make call.
func (s *scan) newSlice(e ast.Expr) bool {
	switch e := ast.Unparen(e).(type) {
	case *ast.CompositeLit:
		return true
	case *ast.Ident:
		_, isNil := s.info.Uses[e].(*types.Nil)

		return isNil || e == nilLiteral
	case *ast.CallExpr:
		return typeinfo.IsBuiltin(s.info, e, "make")
	}

	return false
}

// isSelfAppend reports whether call is append(self, ...).
func (s *scan) isSelfAppend(self ast.Expr, call *ast.CallExpr) bool {
	if !typeinfo.IsBuiltin(s.info, call, "append") || len(call.Args) == 0 {
		return false
	}

	a, b := ast.Unparen(self), ast.Unparen(call.Args[0])
	ia, _ := a.(*ast.Ident)
	ib, _ := b.(*ast.Ident)

	if ia != nil || ib != nil {
		return ia != nil && ib != nil && s.objOf(ia) == s.objOf(ib)
	}

	return types.ExprString(a) == types.ExprString(b)
}

func isSlice(t types.Type) bool {
	_, ok := t.Underlying().(*types.Slice)

	return ok
}

// markSelfAppends finds the statements `x = append(x, ...)` and
// `m[k] = append(m[k], ...)` that write only to a slice nothing else holds.
func (s *scan) markSelfAppends() {
	ast.Inspect(s.file, func(n ast.Node) bool {
		a, _ := n.(*ast.AssignStmt)
		if a == nil || a.Tok != token.ASSIGN || len(a.Lhs) != len(a.Rhs) {
			return true
		}

		for i, r := range a.Rhs {
			if call, _ := ast.Unparen(r).(*ast.CallExpr); call != nil && s.isSelfAppend(a.Lhs[i], call) && s.ownsSlices(a.Lhs[i]) {
				s.selfAppend[call] = true
			}
		}

		return true
	})
}

// ownsSlices reports whether lhs is a variable that only holds slices of its own, or a map that does.
func (s *scan) ownsSlices(lhs ast.Expr) bool {
	switch e := ast.Unparen(lhs).(type) {
	case *ast.Ident:
		v := s.cand(e)

		return v != nil && s.fresh(v) && isSlice(v.Type())
	case *ast.IndexExpr:
		id, _ := ast.Unparen(e.X).(*ast.Ident)
		v := s.cand(id)

		return v != nil && s.fresh(v) && !s.badElem[v] && isMapType(v.Type())
	}

	return false
}

// placeOf says why a statement under parent cannot be dropped: a statement
// in a list is free to go.
func placeOf(parent, n ast.Node) string {
	switch p := parent.(type) {
	case *ast.BlockStmt, *ast.CaseClause:
		return ""
	case *ast.CommClause:
		if p.Comm == n {
			return "a select case"
		}

		return ""
	case *ast.IfStmt:
		return "the init of an if"
	case *ast.ForStmt:
		return "the init or post of a for"
	case *ast.SwitchStmt, *ast.TypeSwitchStmt:
		return "the init of a switch"
	case *ast.LabeledStmt:
		return "a labeled statement"
	}

	return "a position this fixer does not handle"
}

// findSites finds the statements that write candidates, and for each use of
// a candidate the sites around it.
func (s *scan) findSites() {
	var (
		stack     []ast.Node
		siteStack []*site
	)

	ast.Inspect(s.file, func(n ast.Node) bool {
		if n == nil {
			if len(siteStack) > 0 && siteStack[len(siteStack)-1].node == stack[len(stack)-1] {
				siteStack = siteStack[:len(siteStack)-1]
			}

			stack = stack[:len(stack)-1]

			return true
		}

		if st := s.siteFor(n, stack); st != nil {
			s.sites = append(s.sites, st)
			s.siteOf[n] = st
			siteStack = append(siteStack, st)

			for _, e := range st.elems {
				if e.v == nil {
					continue
				}

				s.targetID[e.id] = true
				s.byVar[e.v] = append(s.byVar[e.v], st)
			}
		}

		if id, ok := n.(*ast.Ident); ok {
			if v, ok := s.info.Uses[id].(*types.Var); ok && s.cands[v] != nil {
				s.uses[v] = append(s.uses[v], use{id, slices.Clone(siteStack), inConditions(stack, id)})
			}
		}

		stack = append(stack, n)

		return true
	})
}

// inConditions returns the ifs among the nodes above id that hold it in their condition.
func inConditions(stack []ast.Node, id *ast.Ident) []*ast.IfStmt {
	var ifs []*ast.IfStmt

	for _, n := range stack {
		if is, ok := n.(*ast.IfStmt); ok && is.Cond.Pos() <= id.Pos() && id.End() <= is.Cond.End() {
			ifs = append(ifs, is)
		}
	}

	return ifs
}

func (s *scan) siteFor(n ast.Node, stack []ast.Node) *site {
	switch n := n.(type) {
	case *ast.AssignStmt:
		return s.assignSite(n, placeOf(parentOf(stack, 1), n))
	case *ast.IncDecStmt:
		return s.incDecSite(n, placeOf(parentOf(stack, 1), n))
	case *ast.ExprStmt:
		return s.deleteSite(n, placeOf(parentOf(stack, 1), n))
	case *ast.ValueSpec:
		decl, _ := parentOf(stack, 1).(*ast.GenDecl)
		stmt, _ := parentOf(stack, 2).(*ast.DeclStmt)

		if decl == nil || stmt == nil {
			return nil
		}

		return s.specSite(n, decl, placeOf(parentOf(stack, 3), stmt))
	}

	return nil
}

func (s *scan) assignSite(a *ast.AssignStmt, place string) *site {
	st := &site{node: a, assign: a, place: place}

	if a.Tok != token.ASSIGN && a.Tok != token.DEFINE {
		t, ok := s.target(a.Lhs[0])
		if !ok {
			return nil
		}

		st.elems = []elem{t.elem()}
		st.reason = firstReason(t.reason, s.opReason(a.Tok, a.Lhs[0], a.Rhs[0]), s.exprReason(a.Rhs[0]))

		return st
	}

	found := false

	for _, l := range a.Lhs {
		var e elem

		switch id, _ := ast.Unparen(l).(*ast.Ident); {
		case id != nil && id.Name == "_":
			e.blank = true
		case id != nil:
			if v := s.cand(id); v != nil {
				e = elem{v: v, id: id, plain: l == ast.Expr(id)}
			}
		case len(a.Lhs) == 1:
			if t, ok := s.target(l); ok {
				e = t.elem()
				st.reason = t.reason
			}
		}

		found = found || e.v != nil
		st.elems = append(st.elems, e)
	}

	if !found {
		return nil
	}

	st.reason = firstReason(st.reason, s.exprReason(a.Rhs...))

	return st
}

func (s *scan) incDecSite(a *ast.IncDecStmt, place string) *site {
	t, ok := s.target(a.X)
	if !ok {
		return nil
	}

	return &site{node: a, place: place, elems: []elem{t.elem()}, reason: t.reason}
}

// deleteSite recognizes delete(m, k) on a map nothing else holds.
func (s *scan) deleteSite(x *ast.ExprStmt, place string) *site {
	call, _ := x.X.(*ast.CallExpr)
	if call == nil || !typeinfo.IsBuiltin(s.info, call, "delete") || len(call.Args) != 2 {
		return nil
	}

	t, ok := s.target(call.Args[0])
	if !ok || !t.plain || !s.fresh(t.v) || !isMapType(t.v.Type()) {
		return nil
	}

	t.reason = firstReason(s.keyReason(t.v.Type()), s.exprReason(call.Args[1]))

	return &site{node: x, place: place, elems: []elem{t.elem()}, reason: t.reason}
}

func (s *scan) specSite(spec *ast.ValueSpec, decl *ast.GenDecl, place string) *site {
	if decl.Tok != token.VAR {
		return nil
	}

	st := &site{node: spec, spec: spec, decl: decl, place: place}
	found := false

	for _, id := range spec.Names {
		var e elem

		switch v := s.cand(id); {
		case id.Name == "_":
			e.blank = true
		case v != nil:
			e = elem{v: v, id: id, plain: true}
		}

		found = found || e.v != nil
		st.elems = append(st.elems, e)
	}

	if !found {
		return nil
	}

	st.reason = s.exprReason(spec.Values...)

	return st
}

// target is the left-hand side of a write to a candidate.
type target struct {
	v      *types.Var
	id     *ast.Ident
	plain  bool
	reason string
}

func (t target) elem() elem { return elem{v: t.v, id: t.id, plain: t.plain} }

// target recognizes the writes that touch only the variable: the variable,
// an element of a map nothing else holds, and a field of a struct value.
func (s *scan) target(e ast.Expr) (target, bool) {
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		if v := s.cand(e); v != nil {
			return target{v: v, id: e, plain: true}, true
		}
	case *ast.IndexExpr:
		id, _ := ast.Unparen(e.X).(*ast.Ident)

		v := s.cand(id)
		if v == nil || !s.fresh(v) || !isMapType(v.Type()) {
			return target{}, false
		}

		return target{v: v, id: id, reason: firstReason(s.keyReason(v.Type()), s.exprReason(e.Index))}, true
	case *ast.SelectorExpr:
		var x ast.Expr = e

		for {
			sel, ok := ast.Unparen(x).(*ast.SelectorExpr)
			if !ok {
				break
			}

			se := s.info.Selections[sel]
			if se == nil || se.Kind() != types.FieldVal || se.Indirect() {
				return target{}, false
			}

			x = sel.X
		}

		id, _ := ast.Unparen(x).(*ast.Ident)
		if v := s.cand(id); v != nil {
			if _, ok := v.Type().Underlying().(*types.Struct); ok {
				return target{v: v, id: id}, true
			}
		}
	}

	return target{}, false
}

func isMapType(t types.Type) bool {
	_, ok := t.Underlying().(*types.Map)

	return ok
}

func (s *scan) keyReason(mapType types.Type) string {
	if !hashSafe(mapType.Underlying().(*types.Map).Key()) {
		return "uses a map with interface keys, which can panic"
	}

	return ""
}

func firstReason(reasons ...string) string {
	for _, r := range reasons {
		if r != "" {
			return r
		}
	}

	return ""
}
