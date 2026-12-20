package refactor

import (
	"bytes"
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/go/ast/inspector"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/analyzers/stmtfacts"
	pkgtypes "github.com/mamaar/gorefactor/pkg/types"
)

// changesReturns reports whether op adds or removes a result.
func (op *ChangeSignatureOperation) changesReturns() bool {
	return op.NewReturnPosition >= 0 || op.RemovedReturnIndex >= 0
}

// planRemoveReturn finds the result of the target that NewReturns lacks. Of
// equal neighbours it is the last.
func (op *ChangeSignatureOperation) planRemoveReturn(file *pkgtypes.File, typeName, methodName string, isIface bool) error {
	if op.forwardedSeed {
		return nil // the planner gave the index of the result that the forwarded declaration shares
	}

	var old []string

	if isIface {
		old = op.extractInterfaceMethodReturns(file, typeName, methodName)
	} else {
		decl := op.findFunction(file, op.FunctionName)
		if decl == nil {
			return nil // collectConcreteChanges reports it
		}

		old = signatureOf(decl.Type).returns
	}

	sameType := func(a, b string) bool { return normalizeType(a) == normalizeType(b) }

	for i := range slices.Backward(old) {
		if slices.EqualFunc(slices.Delete(slices.Clone(old), i, i+1), op.NewReturns, sameType) {
			op.RemovedReturnIndex = i
			return nil
		}
	}

	return fmt.Errorf("remove_return: returns must be the current %d results (%s) with exactly one removed", len(old), strings.Join(old, ", "))
}

// changedFuncs returns the functions whose signature changes: the target and,
// with propagate, the interface methods and implementations that change with it.
func (op *ChangeSignatureOperation) changedFuncs(
	pkg *pkgtypes.Package, file *pkgtypes.File,
	typeName, methodName string, isIface bool, members []*gotypes.Func,
) ([]*gotypes.Func, error) {
	var target *gotypes.Func

	if isIface {
		var err error

		target, err = methodObject(pkg, file, typeName, methodName)
		if err != nil {
			return nil, fmt.Errorf("changed funcs: %w", err)
		}
	} else {
		decl := op.findFunction(file, op.FunctionName)
		if decl != nil && pkg.TypesInfo != nil {
			target, _ = pkg.TypesInfo.Defs[decl.Name].(*gotypes.Func)
		}
	}

	if target == nil {
		return nil, fmt.Errorf("%s: no type information for %s; it cannot be changed by object identity", op.subcommandName(), op.FunctionName)
	}

	return append([]*gotypes.Func{target}, members...), nil
}

// markNamed records the declarations the request itself changes, before the
// forwarders of the change are added.
func (op *ChangeSignatureOperation) markNamed() {
	op.named = op.namedElsewhere.Clone()

	for _, d := range op.altered {
		if op.forwardedSeed {
			op.forwardedKeys = append(op.forwardedKeys, d.Key)
		} else {
			op.named[d.Key] = struct{}{}
		}
	}
}

// declKeyOf returns the key of the function declaration d.
func declKeyOf(d *funcDecl) pkgtypes.SymbolKey {
	return pkgtypes.SymbolKey{PkgPath: d.Pkg.ImportPath, Recv: receiverTypeName(d.Decl), Name: d.Decl.Name.Name}
}

// planReturns rewrites the return statements of each target and the calls to
// it, and records every site it cannot rewrite as a refusal. It returns the
// number of call sites it rewrote.
func (op *ChangeSignatureOperation) planReturns(
	ws *pkgtypes.Workspace, idx *analysis.ReferenceIndex, targets []*gotypes.Func, plan *pkgtypes.RefactoringPlan,
) (int, error) {
	if !idx.HasTypeInfo() {
		return 0, fmt.Errorf("%s: no type information; the workspace must be type-checked first", op.subcommandName())
	}

	n := targets[0].Signature().Results().Len()

	if op.NewReturnPosition >= 0 && len(op.NewReturns) != n+1 {
		return 0, fmt.Errorf("add_return: returns must list the current %d results plus the added one, got %d", n, len(op.NewReturns))
	}

	decls := buildFuncDeclIndex(ws)
	lost := op.lostAssignments(idx, targets)
	var calls []plannedCall

	for _, t := range targets {
		for _, u := range idx.NonCallUsesOf(t) {
			op.refuse(ws, u.Pos, fmt.Sprintf("%s is used as a func value, so its results cannot be changed", t.Name()))
		}

		for _, site := range idx.CallSitesOf(t) {
			fold := foldPlan{Refusals: addedResultRefusals(site)}
			if op.RemovedReturnIndex >= 0 {
				fold = op.removedFold(idx, site, lost)
			}

			calls = append(calls, plannedCall{site: site, target: t, fold: fold})
		}
	}

	live := op.liveCalls(ws, calls)

	for _, t := range targets {
		d := decls[canonicalFunc(t)]
		if d != nil && d.Decl != nil {
			op.planReturnBody(ws, d, n, lost, plan, func(p token.Pos) bool {
				return slices.ContainsFunc(live, func(c plannedCall) bool { return c.site.File == d.File && foldDeletes(c.fold, p) })
			})
		}
	}

	sites := 0

	for _, c := range live {
		if op.planReturnCall(ws, c, plan) {
			sites++
		}
	}

	return sites, nil
}

// lostAssignments returns the assignments of a call to a target that give the
// removed result a variable: after the change they no longer write it.
func (op *ChangeSignatureOperation) lostAssignments(idx *analysis.ReferenceIndex, targets []*gotypes.Func) map[*ast.AssignStmt]bool {
	lost := make(map[*ast.AssignStmt]bool)

	if op.RemovedReturnIndex < 0 {
		return lost
	}

	for _, t := range targets {
		for _, site := range idx.CallSitesOf(t) {
			use, parent := callUseOf(site.Cursor)
			if use == useAssigned && op.RemovedReturnIndex < len(parent.(*ast.AssignStmt).Lhs) {
				lost[parent.(*ast.AssignStmt)] = true
			}
		}
	}

	return lost
}

// removedFold plans how the call at site loses its removed result. A call
// returned whole by a function that changes with the target needs no edit;
// one returned by a function that does not is refused.
func (op *ChangeSignatureOperation) removedFold(idx *analysis.ReferenceIndex, site analysis.CallSite, lost map[*ast.AssignStmt]bool) foldPlan {
	ret, decl := forwardOf(site)

	switch {
	case ret == nil:
		return removedResultFold(site.Pkg.TypesInfo, idx, site, op.RemovedReturnIndex, lost)
	case op.forwards[ret] || op.PropagateToInterface:
		return foldPlan{} // the function changes too, or propagate recorded why it cannot
	}

	op.forwardRefused = true

	return foldPlan{Refusals: []returnRefusal{forwardRefusal(site, decl)}}
}

// plannedCall is a call site of a target with how its result change folds.
type plannedCall struct {
	site   analysis.CallSite
	target *gotypes.Func
	fold   foldPlan
}

// liveCalls returns the calls that are not deleted with the dead branch of
// another call's fold, after recording the refusals of the rest. Folds that
// edit the same source are refused too.
func (op *ChangeSignatureOperation) liveCalls(ws *pkgtypes.Workspace, calls []plannedCall) []plannedCall {
	var live []plannedCall

	for i, c := range calls {
		deleted := slices.ContainsFunc(calls[:i:i], func(o plannedCall) bool { return o.site.File == c.site.File && foldDeletes(o.fold, c.site.Call.Pos()) }) ||
			slices.ContainsFunc(calls[i+1:], func(o plannedCall) bool { return o.site.File == c.site.File && foldDeletes(o.fold, c.site.Call.Pos()) })
		if !deleted {
			live = append(live, c)
		}
	}

	for i, c := range live {
		for _, r := range c.fold.Refusals {
			op.refuse(ws, r.Pos, r.Reason)
		}

		for _, o := range live[:i] {
			if o.site.File != c.site.File {
				continue
			}

			for _, e1 := range c.fold.Edits {
				for _, e2 := range o.fold.Edits {
					if e1.Start < e2.End && e2.Start < e1.End {
						op.refuse(ws, e1.Start, "this nil check is folded together with the one of another removed error result at "+ws.FileSet.Position(e2.Start).String()+", which cannot be done")
					}
				}
			}
		}
	}

	return live
}

// foldDeletes reports whether the fold deletes the source at pos.
func foldDeletes(f foldPlan, pos token.Pos) bool {
	return slices.ContainsFunc(f.Dropped, func(r [2]token.Pos) bool { return r[0] <= pos && pos < r[1] })
}

// namedResultsAfterChange returns the named results of decl with the change
// applied: the added result is blank.
func (op *ChangeSignatureOperation) namedResultsAfterChange(decl *ast.FuncDecl) []Parameter {
	results := op.extractNamedReturnParams(decl.Type)
	if op.RemovedReturnIndex >= 0 {
		return slices.Delete(results, op.RemovedReturnIndex, op.RemovedReturnIndex+1)
	}

	return append(results, Parameter{Name: "_", Type: op.NewReturns[op.NewReturnPosition]})
}

// planReturnBody rewrites the return statements of d, a function with n results,
// and refuses the ones it cannot. It leaves those at positions that dropped
// reports deleted, by the fold of a call.
func (op *ChangeSignatureOperation) planReturnBody(ws *pkgtypes.Workspace, d *funcDecl, n int, lost map[*ast.AssignStmt]bool, plan *pkgtypes.RefactoringPlan, dropped func(token.Pos) bool) {
	if d.Decl.Body == nil {
		return
	}

	content := d.File.OriginalContent
	info := d.Pkg.TypesInfo

	list := d.Decl.Body.List
	if n == 0 && op.NewReturnPosition >= 0 && (len(list) == 0 || !stmtfacts.Terminates(info, list[len(list)-1])) {
		op.refuse(ws, d.Decl.Name.Pos(), fmt.Sprintf("%s has no results and does not end in a return, so an added result has nothing to return", d.Decl.Name.Name))
	}

	losesError := false

	if op.RemovedReturnIndex >= 0 {
		op.refuseUsedResultName(ws, d, n, lost, dropped)
	}

	key := declKeyOf(d)
	if !op.named.Has(key) && (op.forwarded[d.Decl] || op.forwardedSeed || op.forwardedElsewhere.Has(key)) {
		fn, ok := info.Defs[d.Decl.Name].(*gotypes.Func)
		losesError = ok && gotypes.AssignableTo(fn.Signature().Results().At(op.RemovedReturnIndex).Type(), errorType)
	}

	walkBodyForReturnStmts(d.Decl.Body, func(ret *ast.ReturnStmt) {
		if dropped(ret.Pos()) {
			return
		}

		if op.forwards[ret] {
			op.planForward(ws, d, ret, n, plan)
			return
		}

		if len(ret.Results) != n {
			reason := "return forwards a multi-value call, so its results cannot be changed"
			if len(ret.Results) == 0 {
				reason = "bare return of named results would change meaning"
			}

			op.refuse(ws, ret.Pos(), reason)

			return
		}

		if losesError && !isUniverseNil(info, ret.Results[op.RemovedReturnIndex]) {
			op.refuse(ws, ret.Results[op.RemovedReturnIndex].Pos(), fmt.Sprintf("%s forwards a result that is being removed, and this return gives an error other than nil there, which would be lost", d.Decl.Name.Name))
			return
		}

		values := splitReturnValueTexts(ret, content, ws)
		if op.RemovedReturnIndex >= 0 {
			if stmtfacts.HasCallOrReceive(info, []ast.Node{ret.Results[op.RemovedReturnIndex]}) {
				op.refuse(ws, ret.Results[op.RemovedReturnIndex].Pos(), "the returned value being dropped has side effects (a call or a receive)")
				return
			}

			values = append(values[:op.RemovedReturnIndex], values[op.RemovedReturnIndex+1:]...)
		} else {
			values = append(values, op.DefaultReturnValue)
		}

		start, end := ws.FileSet.Position(ret.Pos()).Offset, ws.FileSet.Position(ret.End()).Offset
		newText := strings.TrimSpace("return " + strings.Join(values, ", "))

		if len(values) == 0 {
			from, to, ok := finalReturnSpan(ws.FileSet, content, d.Decl.Body, ret)
			if ok {
				start, end, newText = from, to, ""
			}
		}

		plan.Changes = append(plan.Changes, pkgtypes.Change{
			File:        d.File.Path,
			Start:       start,
			End:         end,
			OldText:     string(content[start:end]),
			NewText:     newText,
			Description: fmt.Sprintf("Update return statement in %s", d.Decl.Name.Name),
		})
		addAffected(plan, d.File.Path)
	})
}

// refuseUsedResultName refuses d when the result being removed is named and the
// body still reads or writes the name after the rewrite: the use would have
// nothing to refer to. A use the rewrite deletes is none: the value in the
// dropped slot of a return, the variable of a call that loses its result, the
// source a fold deletes. Nor is one that follows a `:=` among the body's own
// statements that gives the name its type back: that declares the variable now.
func (op *ChangeSignatureOperation) refuseUsedResultName(ws *pkgtypes.Workspace, d *funcDecl, n int, lost map[*ast.AssignStmt]bool, dropped func(token.Pos) bool) {
	info := d.Pkg.TypesInfo

	fn, ok := info.Defs[d.Decl.Name].(*gotypes.Func)
	if !ok {
		return
	}

	result := fn.Signature().Results().At(op.RemovedReturnIndex)
	if result.Name() == "" {
		return
	}

	gone := make(map[*ast.Ident]bool)

	walkBodyForReturnStmts(d.Decl.Body, func(ret *ast.ReturnStmt) {
		if !op.forwards[ret] && len(ret.Results) == n {
			ast.Inspect(ret.Results[op.RemovedReturnIndex], func(x ast.Node) bool {
				if id, ok := x.(*ast.Ident); ok {
					gone[id] = true
				}

				return true
			})
		}
	})

	addressed := addressedIdents(info, d.Decl.Body)
	redefined, retyped := redefinitionOf(info, d.Decl.Body, result, op.RemovedReturnIndex, lost)
	inLiteral := make(map[*ast.Ident]bool)

	ast.Inspect(d.Decl.Body, func(x ast.Node) bool {
		assign, ok := x.(*ast.AssignStmt)
		if ok && lost[assign] && op.RemovedReturnIndex < len(assign.Lhs) {
			if id, ok := assign.Lhs[op.RemovedReturnIndex].(*ast.Ident); ok {
				gone[id] = true
			}
		}

		lit, ok := x.(*ast.FuncLit)
		if ok {
			ast.Inspect(lit.Body, func(y ast.Node) bool {
				if id, ok := y.(*ast.Ident); ok {
					inLiteral[id] = true
				}

				return true
			})
		}

		id, ok := x.(*ast.Ident)
		if !ok || info.Uses[id] != result || gone[id] || dropped(id.Pos()) {
			return true
		}

		if addressed[id] {
			op.refuse(ws, id.Pos(), fmt.Sprintf("%s names the result being removed %s and takes its address here, so a write through the pointer after the return would have nothing to refer to", d.Decl.Name.Name, result.Name()))
			return true
		}

		if retyped != nil && slices.Contains(retyped.Lhs, ast.Expr(id)) {
			op.refuse(ws, id.Pos(), fmt.Sprintf("%s names the result being removed %s and %s", d.Decl.Name.Name, result.Name(), retypeReason(info, retyped, result)))

			return true
		}

		// A closure may run after the return, where it sees the returned value.
		if redefined != nil && !inLiteral[id] && (id.Pos() >= redefined.End() || slices.Contains(redefined.Lhs, ast.Expr(id))) {
			return true
		}

		op.refuse(ws, id.Pos(), fmt.Sprintf("%s names the result being removed %s and uses it here, so the use would have nothing to refer to", d.Decl.Name.Name, result.Name()))

		return true
	})
}

// addressedIdents returns the identifiers in body that name a variable whose
// address an expression takes: &v, a pointer-receiver method of v, v[:] of an
// array, or any of them on a field or element of v.
func addressedIdents(info *gotypes.Info, body *ast.BlockStmt) map[*ast.Ident]bool {
	out := make(map[*ast.Ident]bool)

	ast.Inspect(body, func(n ast.Node) bool {
		var operand ast.Expr

		switch n := n.(type) {
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				operand = n.X
			}
		case *ast.SliceExpr:
			if isArray(info, n.X) {
				operand = n.X
			}
		case *ast.SelectorExpr:
			sel := info.Selections[n]
			if sel != nil && sel.Kind() == gotypes.MethodVal && !sel.Indirect() {
				recv := sel.Obj().(*gotypes.Func).Signature().Recv()
				if _, ptr := recv.Type().(*gotypes.Pointer); ptr {
					operand = n.X
				}
			}
		}

		if operand != nil {
			id := variableOf(info, operand)
			if id != nil {
				out[id] = true
			}
		}

		return true
	})

	return out
}

// isArray reports whether e has an array type. An expression without a type
// (cgo, a missing import) is not an array.
func isArray(info *gotypes.Info, e ast.Expr) bool {
	t := info.TypeOf(e)
	if t == nil {
		return false
	}

	_, ok := t.Underlying().(*gotypes.Array)

	return ok
}

// variableOf returns the identifier of the variable that e is a part of, or
// nil when e is not stored in one: not through a pointer or a slice.
func variableOf(info *gotypes.Info, e ast.Expr) *ast.Ident {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident:
			return x
		case *ast.SelectorExpr:
			sel := info.Selections[x]
			if sel == nil || sel.Kind() != gotypes.FieldVal || sel.Indirect() {
				return nil
			}

			e = x.X
		case *ast.IndexExpr:
			if !isArray(info, x.X) {
				return nil
			}

			e = x.X
		default:
			return nil
		}
	}
}

// redefinitionOf returns the first `:=` among the statements of body that
// assigns the named result, survives the change and gives the result its own
// type, or nil. Once the result is gone that `:=` declares the variable; a
// `:=` that is a call losing the result does not. It is nil in a body with a
// goto, which can reach a use before the declaration. retyped is the `:=` that
// would give the result another type.
func redefinitionOf(info *gotypes.Info, body *ast.BlockStmt, result *gotypes.Var, idx int, lost map[*ast.AssignStmt]bool) (redefined, retyped *ast.AssignStmt) {
	if stmtfacts.HasGoto(body.List) {
		return nil, nil
	}

	for _, stmt := range body.List {
		assign, ok := stmt.(*ast.AssignStmt)
		if !ok || assign.Tok != token.DEFINE {
			continue
		}

		for i, l := range assign.Lhs {
			id, ok := l.(*ast.Ident)
			if !ok || info.Uses[id] != result || lost[assign] && i == idx {
				continue
			}

			if defineKeepsType(info, assign, result) {
				return assign, nil
			}

			return nil, assign
		}
	}

	return nil, nil
}

// finalReturnSpan returns the span to delete for ret when it is the last
// statement of body, so no redundant trailing return is left. It takes the
// lines ret has to itself, which no edit of an earlier statement reaches, and
// otherwise the separator before it. It declines when a comment sits in that
// separator or follows the return.
func finalReturnSpan(fset *token.FileSet, content []byte, body *ast.BlockStmt, ret *ast.ReturnStmt) (start, end int, ok bool) {
	list := body.List
	if list[len(list)-1] != ret {
		return 0, 0, false
	}

	start, end = fset.Position(ret.Pos()).Offset, fset.Position(ret.End()).Offset

	lines, lineEnd := wholeLines(content, start, end)
	if lineEnd != end {
		for lines > 1 && len(bytes.TrimSpace(content[blankLineStart(content, lines-1):lines])) == 0 {
			lines = blankLineStart(content, lines-1)
		}

		return lines, lineEnd, true
	}

	prev := body.Lbrace + 1
	if len(list) > 1 {
		prev = list[len(list)-2].End()
	}

	from := fset.Position(prev).Offset
	gap := string(content[from:start])
	rest, _, _ := strings.Cut(string(content[end:]), "\n")
	rest = strings.TrimLeft(rest, " \t;")

	return from, end, strings.Trim(gap, " \t\r\n;") == "" && !strings.HasPrefix(rest, "/")
}

// blankLineStart returns the offset of the start of the line that ends at the
// line break content[nl].
func blankLineStart(content []byte, nl int) int {
	return bytes.LastIndexByte(content[:nl], '\n') + 1
}

// planReturnCall rewrites the call site of c and reports whether it did. A
// call with refusals is left as it is. The edits that fold nil checks are also
// recorded in op.removedSpans, to find the imports they free.
func (op *ChangeSignatureOperation) planReturnCall(
	ws *pkgtypes.Workspace, c plannedCall, plan *pkgtypes.RefactoringPlan,
) bool {
	if len(c.fold.Refusals) > 0 {
		return false
	}

	site, target := c.site, c.target

	content := site.File.OriginalContent
	off := func(p token.Pos) int { return ws.FileSet.Position(p).Offset }
	name := target.Name()
	_, parent := callUseOf(site.Cursor)
	var change pkgtypes.Change

	switch p := parent.(type) {
	case *ast.ExprStmt:
		if op.RemovedReturnIndex >= 0 {
			return false // an unused result needs no change
		}

		blanks := strings.TrimSuffix(strings.Repeat("_, ", len(op.NewReturns)), ", ")
		change = pkgtypes.Change{
			Start: off(p.Pos()), End: off(p.Pos()), NewText: blanks + " = ",
			Description: fmt.Sprintf("Capture discarded return values for call to %s", name),
		}
	case *ast.AssignStmt:
		change = op.assignChange(p, site.Call, site.Pkg.TypesInfo, content, off, name)
	default:
		return false // go and defer statements discard every result
	}

	change.File = site.File.Path
	change.OldText = string(content[change.Start:change.End])
	plan.Changes = append(plan.Changes, change)

	for _, e := range c.fold.Edits {
		fc := foldChange(ws, site.File, e)
		plan.Changes = append(plan.Changes, fc)
		op.removedSpans = append(op.removedSpans, fc)
	}

	addAffected(plan, site.File.Path)

	return true
}

// assignChange returns the change that adds a blank to, or drops the variable
// of the removed result from, the left side of assign, whose right side is call. A `:=`
// left with no new variable becomes `=`.
func (op *ChangeSignatureOperation) assignChange(assign *ast.AssignStmt, call *ast.CallExpr, info *gotypes.Info, content []byte, off func(token.Pos) int, name string) pkgtypes.Change {
	last := assign.Lhs[len(assign.Lhs)-1]
	if op.NewReturnPosition >= 0 {
		return pkgtypes.Change{
			Start: off(last.End()), End: off(last.End()), NewText: ", _",
			Description: fmt.Sprintf("Update assignment LHS for call to %s", name),
		}
	}

	if len(assign.Lhs) == 1 {
		return pkgtypes.Change{
			Start: off(assign.Pos()), End: off(assign.End()),
			NewText:     string(content[off(call.Pos()):off(call.End())]),
			Description: fmt.Sprintf("Remove assignment LHS for call to %s", name),
		}
	}

	i := op.RemovedReturnIndex
	change := pkgtypes.Change{Description: fmt.Sprintf("Update assignment LHS for call to %s", name)}
	after := "" // what stays of the left side after the removed variable

	if i == len(assign.Lhs)-1 {
		change.Start, change.End = off(assign.Lhs[i-1].End()), off(last.End())
	} else {
		change.Start, change.End = off(assign.Lhs[i].Pos()), off(assign.Lhs[i+1].Pos())
		after = string(content[change.End:off(last.End())])
	}

	declares := slices.ContainsFunc(assign.Lhs, func(l ast.Expr) bool {
		id, ok := l.(*ast.Ident)
		return ok && l != assign.Lhs[i] && id.Name != "_" && info.Defs[id] != nil
	})
	if assign.Tok == token.DEFINE && !declares {
		change.End, change.NewText = off(assign.TokPos)+len(token.DEFINE.String()), after+" ="
	}

	return change
}

func addAffected(plan *pkgtypes.RefactoringPlan, file string) {
	if !contains(plan.AffectedFiles, file) {
		plan.AffectedFiles = append(plan.AffectedFiles, file)
	}
}

// returnRefusal is a site that stops a return change.
type returnRefusal struct {
	Pos    token.Pos
	Reason string
	// Read is the read of the removed result's variable that causes the refusal
	// unless it folds as a nil check; nil for any other.
	Read *analysis.ValueUse
}

// callUse is how the result of a call is used.
type callUse int

const (
	useDiscarded callUse = iota // an expression, go or defer statement
	useAssigned                 // the whole right side of = or :=
	useEmbedded                 // anything else: an argument, operand, return value, declaration
)

// callUseOf classifies the call at call by its parent node and returns that parent.
func callUseOf(call inspector.Cursor) (callUse, ast.Node) {
	parent := call.Parent().Node()
	switch p := parent.(type) {
	case *ast.ExprStmt, *ast.GoStmt, *ast.DeferStmt:
		return useDiscarded, parent
	case *ast.AssignStmt:
		if (p.Tok == token.ASSIGN || p.Tok == token.DEFINE) && len(p.Rhs) == 1 && p.Rhs[0] == call.Node() {
			return useAssigned, parent
		}
	}

	return useEmbedded, parent
}

// addedResultRefusals returns why the call at site cannot take an added
// result: only statements and assignments can.
func addedResultRefusals(site analysis.CallSite) []returnRefusal {
	use, _ := callUseOf(site.Cursor)
	if use == useEmbedded {
		return []returnRefusal{embeddedCallRefusal(site.Call, "extended")}
	}

	return nil
}

func embeddedCallRefusal(call *ast.CallExpr, verb string) returnRefusal {
	return returnRefusal{Pos: call.Pos(), Reason: fmt.Sprintf("the call is used in an expression or declaration (a return value, argument or operand), so its results cannot be %s", verb)}
}

// removedResultFold plans how the call at site loses its result idx. Its
// refusals say why it cannot: the call is used in an expression, or the variable
// it is assigned to is read in a way that cannot fold (the reads are in Read),
// or is a named result returned bare. No refusals means the call can be
// rewritten; the edits then fold the nil checks of an error variable that goes
// away with the result.
func removedResultFold(info *gotypes.Info, refs *analysis.ReferenceIndex, site analysis.CallSite, idx int, lost map[*ast.AssignStmt]bool) foldPlan {
	refuse := func(pos token.Pos, why string) foldPlan {
		return foldPlan{Refusals: []returnRefusal{{Pos: pos, Reason: why}}}
	}

	use, parent := callUseOf(site.Cursor)
	switch use {
	case useEmbedded:
		return foldPlan{Refusals: []returnRefusal{embeddedCallRefusal(site.Call, "reduced")}}
	case useDiscarded:
		return foldPlan{}
	}

	assign := parent.(*ast.AssignStmt)
	if idx >= len(assign.Lhs) {
		return refuse(site.Call.Pos(), "the assignment does not match the call's results")
	}

	id, ok := assign.Lhs[idx].(*ast.Ident)
	if !ok {
		return refuse(assign.Lhs[idx].Pos(), "the removed result is stored in a field or element, which would stop being assigned")
	}

	if id.Name == "_" {
		return foldPlan{}
	}

	obj := info.ObjectOf(id)
	if obj == nil {
		return refuse(id.Pos(), fmt.Sprintf("no type information to check whether %s is read", id.Name))
	}

	fn := enclosingFunc(site.Cursor)
	// Statement order decides which reads see the call's value only when nothing
	// but fn's own statements can read the variable.
	// A named result is never private: a deferred recover returns its value.
	private := obj.Pos() >= fn.Pos() && obj.Pos() < fn.End() && !isResultVar(obj) && !stmtfacts.Captures(info, funcBody(fn), obj)
	uses := slices.DeleteFunc(refs.NonCallUsesOf(obj), func(u analysis.ValueUse) bool { return u.Pos == id.Pos() })

	var kills []*ast.AssignStmt
	if private {
		kills = killingWrites(site.Cursor, obj, uses)
	}

	var kill *ast.AssignStmt
	if len(kills) > 0 {
		kill = kills[0]
	}

	var plan foldPlan

	switch {
	case info.Defs[id] == obj:
		plan = declaredResultFold(info, site, assign, idx, obj, uses, kills, lost)
	case private:
		plan = reassignedResultFold(info, site, assign, idx, obj, uses, kill)
	default:
		for _, u := range uses {
			if !isAssignTarget(u.Cursor) {
				plan.Refusals = append(plan.Refusals, returnRefusal{Pos: u.Pos, Reason: readReason(obj) + "; it is declared outside the calling function, captured by a func literal or reached through a pointer, so the read cannot be folded"})
			}
		}
	}

	ret := bareReturnOfResult(info, site.Cursor, obj)
	if ret != nil {
		plan.Refusals = append(plan.Refusals, returnRefusal{Pos: ret.Pos(), Reason: fmt.Sprintf("%s is a named result and this bare return reads it", id.Name)})
	}

	return plan
}

// declaredResultFold plans the removal of obj, which the call's `:=` declares
// and so loses its declaration. Every use must fold or go with a dead branch,
// except those after next, the first of writes (the assignments to obj after
// the call in its block) that survives the change, when it is a `:=` that then
// declares obj. A write that is a call losing obj does not survive: the uses
// up to next are the business of that call, which refuses what it cannot fold.
func declaredResultFold(info *gotypes.Info, site analysis.CallSite, assign *ast.AssignStmt, idx int, obj gotypes.Object, uses []analysis.ValueUse, writes []*ast.AssignStmt, lost map[*ast.AssignStmt]bool) foldPlan {
	loses := func(w *ast.AssignStmt) bool {
		id, ok := w.Lhs[min(idx, len(w.Lhs)-1)].(*ast.Ident)
		return lost[w] && ok && info.ObjectOf(id) == obj
	}

	var next *ast.AssignStmt

	for _, w := range writes {
		if !loses(w) {
			next = w
			break
		}
	}

	defines := next != nil && next.Tok == token.DEFINE
	declares := defines && defineKeepsType(info, next, obj)

	var rest []returnRefusal

	for _, u := range uses {
		var w *ast.AssignStmt

		if isAssignTarget(u.Cursor) {
			w = u.Cursor.Parent().Node().(*ast.AssignStmt)
		}

		assigned := returnRefusal{Pos: u.Pos, Reason: fmt.Sprintf("%s is assigned here, so it does not hold only the result being removed", obj.Name())}
		if defines && !declares && w == next {
			assigned.Reason = retypeReason(info, next, obj)
		}

		switch {
		case w != nil && loses(w):
		case len(writes) > 0 && u.Pos >= writes[0].End() && (next == nil || u.Pos < next.Pos()):
			if w != nil {
				rest = append(rest, assigned)
			}
		case declares && (u.Pos >= next.End() || w == next):
		case w != nil:
			rest = append(rest, assigned)
		default:
			rest = append(rest, returnRefusal{Pos: u.Pos, Reason: readReason(obj), Read: &u})
		}
	}

	return foldErrorReads(info, site, assign, idx, obj, rest)
}

// isResultVar reports whether obj is a named result.
func isResultVar(obj gotypes.Object) bool {
	v, ok := obj.(*gotypes.Var)
	return ok && v.Kind() == gotypes.ResultVar
}

// defineKeepsType reports whether kill, a `:=` that will declare obj once the
// call no longer does, gives it obj's type.
func defineKeepsType(info *gotypes.Info, kill *ast.AssignStmt, obj gotypes.Object) bool {
	t := definedType(info, kill, obj)
	return t != nil && gotypes.Identical(t, obj.Type())
}

// definedType returns the type kill, a `:=`, gives obj, or nil when it cannot tell.
func definedType(info *gotypes.Info, kill *ast.AssignStmt, obj gotypes.Object) gotypes.Type {
	for i, lhs := range kill.Lhs {
		id, ok := lhs.(*ast.Ident)
		if ok && info.ObjectOf(id) == obj {
			return declaredType(info, kill, i, obj.Pkg())
		}
	}

	return nil
}

// retypeReason says why kill, a `:=` that would declare obj with a type other
// than the result being removed, is refused.
func retypeReason(info *gotypes.Info, kill *ast.AssignStmt, obj gotypes.Object) string {
	if definedType(info, kill, obj) == nil {
		return fmt.Sprintf("the type of the right side of this := that would declare %s is unknown, so it cannot be told to have the type of the result being removed", obj.Name())
	}

	return fmt.Sprintf("this := would declare %s with another type than the result being removed", obj.Name())
}

// declaredType returns the type kill gives its i-th variable when it declares
// it, or nil when it cannot tell. Info records an untyped right side at the
// type of the variable it is assigned to, so a value is checked again on its own.
func declaredType(info *gotypes.Info, kill *ast.AssignStmt, i int, pkg *gotypes.Package) gotypes.Type {
	if len(kill.Rhs) == len(kill.Lhs) {
		return defaultTypeOf(pkg, kill.Pos(), kill.Rhs[i])
	}

	if len(kill.Rhs) != 1 {
		return nil
	}

	call, ok := ast.Unparen(kill.Rhs[0]).(*ast.CallExpr)
	if !ok && i == 1 {
		return gotypes.Typ[gotypes.Bool] // v, ok := m[k], x.(T) or <-c
	}

	if !ok {
		return defaultTypeOf(pkg, kill.Pos(), kill.Rhs[0])
	}

	tuple, ok := info.TypeOf(call).(*gotypes.Tuple)
	if !ok || i >= tuple.Len() {
		return nil
	}

	return tuple.At(i).Type()
}

// defaultTypeOf returns the type `v := e` gives v for an e written at pos, or
// nil when e does not type-check there.
func defaultTypeOf(pkg *gotypes.Package, pos token.Pos, e ast.Expr) gotypes.Type {
	own := &gotypes.Info{Types: make(map[ast.Expr]gotypes.TypeAndValue)}

	err := gotypes.CheckExpr(token.NewFileSet(), pkg, pos, e, own)
	if err != nil || own.TypeOf(e) == nil {
		return nil
	}

	return gotypes.Default(own.TypeOf(e))
}

// reassignedResultFold plans the removal of obj, a variable of the calling
// function that only its own statements read. A read folds only as the nil
// check of the if that runs right after the call's assignment; every other
// read must be one the call's value cannot reach.
func reassignedResultFold(info *gotypes.Info, site analysis.CallSite, assign *ast.AssignStmt, idx int, obj gotypes.Object, uses []analysis.ValueUse, kill *ast.AssignStmt) foldPlan {
	check, checked := checkingIf(site.Cursor.Parent())
	var reads []returnRefusal

	for _, u := range uses {
		switch {
		case isAssignTarget(u.Cursor):
		case cannotReach(site.Cursor, u.Cursor, obj), kill != nil && u.Pos >= kill.End():
		case checked && check.Cond.Pos() <= u.Pos && u.Pos < check.Cond.End():
			reads = append(reads, returnRefusal{Pos: u.Pos, Reason: readReason(obj), Read: &u})
		default:
			reads = append(reads, returnRefusal{Pos: u.Pos, Reason: readReason(obj)})
		}
	}

	return foldErrorReads(info, site, assign, idx, obj, reads)
}

func readReason(obj gotypes.Object) string {
	return fmt.Sprintf("%s holds the result being removed and is read here", obj.Name())
}

// checkingIf returns the if whose condition runs right after the assignment
// at assign: the if it is the init of, or an if without init that follows it
// in the same statement list.
func checkingIf(assign inspector.Cursor) (*ast.IfStmt, bool) {
	ifs, ok := assign.Parent().Node().(*ast.IfStmt)
	if ok {
		return ifs, ifs.Init == assign.Node()
	}

	next, ok := assign.NextSibling()
	if !ok || next.ParentEdgeKind() != assign.ParentEdgeKind() {
		return nil, false
	}

	ifs, ok = next.Node().(*ast.IfStmt)

	return ifs, ok && ifs.Init == nil
}

// cannotReach reports whether the call at from never runs before use, a read
// of obj in the same function: the read comes first, no loop that holds both
// also carries obj from one iteration to the next, and the function has no goto.
func cannotReach(from, use inspector.Cursor, obj gotypes.Object) bool {
	if use.Node().Pos() >= from.Node().Pos() {
		return false
	}

	for c := range from.Enclosing((*ast.FuncDecl)(nil), (*ast.FuncLit)(nil), (*ast.ForStmt)(nil), (*ast.RangeStmt)(nil)) {
		switch n := c.Node().(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			if n.Pos() <= use.Node().Pos() && !declaredWithin(obj, scopeBody(n)) {
				return false
			}
		default:
			return !stmtfacts.HasGoto(funcBody(n).List)
		}
	}

	return false
}

// scopeBody returns the body of a loop, switch or select statement, or nil.
func scopeBody(n ast.Node) *ast.BlockStmt {
	switch n := n.(type) {
	case *ast.ForStmt:
		return n.Body
	case *ast.RangeStmt:
		return n.Body
	case *ast.SwitchStmt:
		return n.Body
	case *ast.TypeSwitchStmt:
		return n.Body
	case *ast.SelectStmt:
		return n.Body
	}

	return nil
}

// declaredWithin reports whether obj is declared inside body, so every execution
// of body has a variable of its own.
func declaredWithin(obj gotypes.Object, body *ast.BlockStmt) bool {
	return body.Lbrace < obj.Pos() && obj.Pos() < body.Rbrace
}

// enclosingFunc returns the innermost function declaration or literal around c.
func enclosingFunc(c inspector.Cursor) ast.Node {
	for fn := range c.Enclosing((*ast.FuncDecl)(nil), (*ast.FuncLit)(nil)) {
		return fn.Node()
	}

	return nil
}

// killingWrites returns the assignments (= or :=) to a local variable obj in
// the same block as the call's assignment and after it, in source order.
// Whenever a later read executes after the call, the first has run in between,
// so the read never sees the call's value. It is nil when a loop, switch or select holds the
// call and obj outlives its body, or the function has a goto, where a break,
// continue or jump could skip it.
func killingWrites(call inspector.Cursor, obj gotypes.Object, uses []analysis.ValueUse) []*ast.AssignStmt {
	block := call.Parent().Parent().Node()

	switch block.(type) {
	case *ast.BlockStmt, *ast.CaseClause, *ast.CommClause:
	default:
		return nil
	}

	for c := range call.Enclosing((*ast.FuncDecl)(nil), (*ast.FuncLit)(nil), (*ast.ForStmt)(nil), (*ast.RangeStmt)(nil), (*ast.SwitchStmt)(nil), (*ast.TypeSwitchStmt)(nil), (*ast.SelectStmt)(nil)) {
		body := scopeBody(c.Node())
		if body == nil {
			if stmtfacts.HasGoto(funcBody(c.Node()).List) {
				return nil
			}

			break
		}

		if !declaredWithin(obj, body) {
			return nil
		}
	}

	var writes []*ast.AssignStmt

	for _, u := range uses {
		if !isAssignTarget(u.Cursor) {
			continue
		}

		stmt := u.Cursor.Parent()
		if stmt.Parent().Node() != block || stmt.Node().Pos() <= call.Parent().Node().End() {
			continue
		}

		writes = append(writes, stmt.Node().(*ast.AssignStmt))
	}

	slices.SortFunc(writes, func(a, b *ast.AssignStmt) int { return cmp.Compare(a.Pos(), b.Pos()) })

	return slices.CompactFunc(writes, func(a, b *ast.AssignStmt) bool { return a == b })
}

// funcBody returns the body of a function declaration or literal.
func funcBody(fn ast.Node) *ast.BlockStmt {
	decl, ok := fn.(*ast.FuncDecl)
	if ok {
		return decl.Body
	}

	return fn.(*ast.FuncLit).Body
}

// bareReturnOfResult returns a bare return in a function enclosing at that
// has obj as a named result, or nil.
func bareReturnOfResult(info *gotypes.Info, at inspector.Cursor, obj gotypes.Object) *ast.ReturnStmt {
	for fn := range at.Enclosing((*ast.FuncDecl)(nil), (*ast.FuncLit)(nil)) {
		var ft *ast.FuncType
		var body *ast.BlockStmt

		switch f := fn.Node().(type) {
		case *ast.FuncDecl:
			ft, body = f.Type, f.Body
		case *ast.FuncLit:
			ft, body = f.Type, f.Body
		}

		named := false

		for _, field := range listOf(ft.Results) {
			for _, n := range field.Names {
				named = named || info.Defs[n] == obj
			}
		}

		if !named || body == nil {
			continue
		}
		var bare *ast.ReturnStmt

		walkBodyForReturnStmts(body, func(r *ast.ReturnStmt) {
			if len(r.Results) == 0 && bare == nil {
				bare = r
			}
		})

		return bare
	}

	return nil
}

// isAssignTarget reports whether the identifier at id is only written: a
// variable on the left side of = or :=.
func isAssignTarget(id inspector.Cursor) bool {
	if id.ParentEdgeKind() != edge.AssignStmt_Lhs {
		return false
	}

	tok := id.Parent().Node().(*ast.AssignStmt).Tok

	return tok == token.ASSIGN || tok == token.DEFINE
}
