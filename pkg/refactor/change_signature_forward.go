package refactor

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	pkgtypes "github.com/mamaar/gorefactor/pkg/types"
)

// forwardOf returns the return statement whose only result is the call at
// site, in parentheses or not, and the function declaration holding it. Both
// are nil for a call anywhere else, including inside a func literal.
func forwardOf(site analysis.CallSite) (*ast.ReturnStmt, *ast.FuncDecl) {
	result := site.Cursor

	for {
		_, ok := result.Parent().Node().(*ast.ParenExpr)
		if !ok {
			break
		}

		result = result.Parent()
	}

	ret, ok := result.Parent().Node().(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 || ret.Results[0] != result.Node() {
		return nil, nil
	}

	decl, ok := enclosingFunc(site.Cursor).(*ast.FuncDecl)
	if !ok {
		return nil, nil
	}

	return ret, decl
}

// withForwarders returns targets plus op.peers and, with propagate, the
// functions that forward a target's results with `return target()`, their
// interface methods and implementations, and the forwarders of those in turn.
// It adds the result change of each to plan and records the forwarding returns
// in op.forwards.
func (op *ChangeSignatureOperation) withForwarders(
	ws *pkgtypes.Workspace, idx *analysis.ReferenceIndex, targets []*gotypes.Func, plan *pkgtypes.RefactoringPlan,
) ([]*gotypes.Func, error) {
	decls := buildFuncDeclIndex(ws)
	in := make(map[*gotypes.Func]bool, len(targets))

	for _, t := range targets {
		in[canonicalFunc(t)] = true
	}

	var survey *ifaceSurvey

	op.forwards = make(map[*ast.ReturnStmt]bool)
	op.forwarded = make(map[*ast.FuncDecl]bool)
	all := slices.Clone(targets)

	for _, peer := range op.peers {
		if survey == nil {
			survey = surveyInterfaces(ws)
		}

		added, err := op.addPeer(ws, survey, decls, peer, in, plan)
		if err != nil {
			return nil, err
		}

		all = append(all, added...)
	}

	for i := 0; i < len(all); i++ { // all grows as forwarders are found
		for _, site := range idx.CallSitesOf(all[i]) {
			ret, decl := forwardOf(site)
			if ret == nil {
				continue
			}

			w, ok := site.Pkg.TypesInfo.Defs[decl.Name].(*gotypes.Func)
			if !ok {
				continue
			}

			w = canonicalFunc(w)
			if !in[w] && op.PropagateToInterface {
				if survey == nil {
					survey = surveyInterfaces(ws)
				}

				added, err := op.addForwarder(ws, survey, decls, w, in, plan)
				if err != nil {
					return nil, err
				}

				all = append(all, added...)
			}

			if in[w] {
				op.forwards[ret] = true
				op.checkForwardedType(ws, all[i], w, ret)
			}
		}
	}

	return all, nil
}

// addForwarder adds the result change of the forwarder w and of the methods
// that must change with it, and returns those it added to in. A function that
// cannot change is recorded as a refusal and left out.
func (op *ChangeSignatureOperation) addForwarder(
	ws *pkgtypes.Workspace, survey *ifaceSurvey, decls map[*gotypes.Func]*funcDecl, w *gotypes.Func,
	in map[*gotypes.Func]bool, plan *pkgtypes.RefactoringPlan,
) ([]*gotypes.Func, error) {
	group := []*gotypes.Func{w}

	if w.Signature().Recv() != nil {
		var err error

		group, err = methodClosure(survey, w, func(f *gotypes.Func, ext ifaceCandidate) error {
			return externalInterfaceError("change", f, ext)
		})
		if err != nil {
			return nil, fmt.Errorf("forwarder %s: %w", funcLabel(w), err)
		}
	}

	return op.addGroup(ws, decls, group, in, plan, true)
}

// addPeer adds the result change of the declaration another build
// configuration changes, and of the methods that change with it. A named peer is
// changed as requested, with the interface rules of the request.
func (op *ChangeSignatureOperation) addPeer(
	ws *pkgtypes.Workspace, survey *ifaceSurvey, decls map[*gotypes.Func]*funcDecl, peer signaturePeer,
	in map[*gotypes.Func]bool, plan *pkgtypes.RefactoringPlan,
) ([]*gotypes.Func, error) {
	f := canonicalFunc(peer.fn)
	if in[f] {
		return nil, nil
	}

	if !peer.named {
		return op.addForwarder(ws, survey, decls, f, in, plan)
	}

	group := []*gotypes.Func{f}

	if f.Signature().Recv() != nil {
		d := decls[f]
		if d == nil {
			return op.addGroup(ws, decls, group, in, plan, false) // reports the missing declaration
		}

		members, err := op.signatureMembers(ws, d.Pkg, d.File, receiverNamed(f).Obj().Name(), f.Name(), d.IfaceField != nil)
		if err != nil {
			return nil, err
		}

		group = append(group, members...)
	}

	return op.addGroup(ws, decls, group, in, plan, false)
}

// addGroup adds the result change of each function of group not yet in in, and
// returns them. forwarded says they change because they forward a removed result.
func (op *ChangeSignatureOperation) addGroup(
	ws *pkgtypes.Workspace, decls map[*gotypes.Func]*funcDecl, group []*gotypes.Func,
	in map[*gotypes.Func]bool, plan *pkgtypes.RefactoringPlan, forwarded bool,
) ([]*gotypes.Func, error) {
	var added []*gotypes.Func

	for _, f := range group {
		f = canonicalFunc(f)
		if in[f] {
			continue
		}

		err := stdMethodError("change", f)
		if err != nil {
			return nil, err
		}

		d := decls[f]
		if d == nil {
			return nil, &pkgtypes.RefactorError{
				Type:    pkgtypes.SymbolNotFound,
				Message: fmt.Sprintf("cannot change %s: its declaration is not in a file of the workspace; no changes were made", funcLabel(f)),
			}
		}

		if op.refuseForwarder(ws, d, f) {
			continue
		}

		in[f] = true
		added = append(added, f)
		key := op.addResultChange(ws, d, f, plan, forwarded)

		if !forwarded {
			op.named[key] = struct{}{}
		}
	}

	return added, nil
}

// refuseForwarder records why the declaration d of f cannot lose a result and
// reports whether it did.
func (op *ChangeSignatureOperation) refuseForwarder(ws *pkgtypes.Workspace, d *funcDecl, f *gotypes.Func) bool {
	if d.Decl == nil {
		return false
	}

	switch {
	case hasTypeParams(d.Decl):
		op.refuse(ws, d.Decl.Name.Pos(), fmt.Sprintf("%s %s", funcLabel(f), genericUnsupported))
	case isTestEntryPoint(d.File.Path, d.Decl):
		op.refuse(ws, d.Decl.Name.Pos(), fmt.Sprintf("%s %s", funcLabel(f), testEntryPointRefusal))
	default:
		return false
	}

	return true
}

// addResultChange adds to plan the removal of the result from the signature of
// d, the declaration of f, records it as altered, and as changed by forwarding
// when forwarded. It returns the key of the declaration.
func (op *ChangeSignatureOperation) addResultChange(ws *pkgtypes.Workspace, d *funcDecl, f *gotypes.Func, plan *pkgtypes.RefactoringPlan, forwarded bool) pkgtypes.SymbolKey {
	var recv string

	if d.Decl == nil {
		recv = receiverNamed(f).Obj().Name()
	} else {
		recv = receiverTypeName(d.Decl)
	}

	key := pkgtypes.SymbolKey{PkgPath: d.Pkg.ImportPath, Recv: recv, Name: f.Name()}
	what := "which forwards a removed result"

	if forwarded {
		if d.Decl != nil {
			op.forwarded[d.Decl] = true
		}

		op.forwardedKeys = append(op.forwardedKeys, key)
	} else {
		what = "which another build configuration changes"
	}

	plan.Changes = append(plan.Changes, op.removedResultChange(ws, d.File, d.FuncType(), fmt.Sprintf("Remove result of %s, %s", funcLabel(f), what)))
	op.recordAltered(d.Pkg, recv, f.Name(), d.File.Path)
	addAffected(plan, d.File.Path)

	return key
}

// removedResultChange returns the change that drops the removed result from the
// result list of ft, a function type declared in file. It keeps the source of
// the results that stay, so every way of changing a declaration agrees.
func (op *ChangeSignatureOperation) removedResultChange(ws *pkgtypes.Workspace, file *pkgtypes.File, ft *ast.FuncType, description string) pkgtypes.Change {
	start, end := op.tokenPosToOffset(ws, ft.Params.End()), op.tokenPosToOffset(ws, ft.Results.End())

	return pkgtypes.Change{
		File:        file.Path,
		Start:       start,
		End:         end,
		OldText:     string(file.OriginalContent[start:end]),
		NewText:     op.resultsWithoutRemoved(ws, file.OriginalContent, ft, start, end),
		Fragment:    true,
		Description: description,
	}
}

// resultsWithoutRemoved returns the source of ft's results, which span
// content[start:end], without the removed one. A single result left unnamed is
// written without parentheses.
func (op *ChangeSignatureOperation) resultsWithoutRemoved(ws *pkgtypes.Workspace, content []byte, ft *ast.FuncType, start, end int) string {
	off := func(p token.Pos) int { return op.tokenPosToOffset(ws, p) }
	fields := ft.Results.List
	field, name := resultSlot(fields, op.RemovedReturnIndex)

	total := 0
	for _, f := range fields {
		total += max(len(f.Names), 1)
	}

	if total == 1 {
		return ""
	}

	if total == 2 && len(fields) == 2 && len(fields[1-field].Names) == 0 {
		other := fields[1-field].Type

		return " " + string(content[off(other.Pos()):off(other.End())])
	}

	from, to := 0, 0

	switch f := fields[field]; {
	case len(f.Names) > 1 && name < len(f.Names)-1:
		from, to = off(f.Names[name].Pos()), off(f.Names[name+1].Pos())
	case len(f.Names) > 1:
		from, to = off(f.Names[name-1].End()), off(f.Names[name].End())
	case field < len(fields)-1:
		from, to = off(f.Pos()), off(fields[field+1].Pos())
	default:
		from, to = lastResultSpan(content, off(fields[field-1].End()), off(f.Pos()), off(f.End()))
	}

	return string(content[start:from]) + string(content[to:end])
}

// lastResultSpan returns what to delete for the last result, which spans
// [pos, endPos), after the previous result that ends at prevEnd: its own lines
// when it has them to itself, else everything from prevEnd.
func lastResultSpan(content []byte, prevEnd, pos, endPos int) (int, int) {
	lineStart := bytes.LastIndexByte(content[:pos], '\n') + 1
	lineEnd := endPos + bytes.IndexByte(content[endPos:], '\n')
	if lineEnd < endPos {
		return prevEnd, endPos
	}

	rest := bytes.TrimLeft(content[endPos:lineEnd], " \t,")

	if len(bytes.TrimSpace(content[lineStart:pos])) > 0 || len(rest) > 0 && !bytes.HasPrefix(rest, []byte("//")) {
		return prevEnd, endPos
	}

	return lineStart, lineEnd + 1
}

// resultSlot returns the field of a result list that holds the result at
// index i, and the position of that result among the field's names.
func resultSlot(fields []*ast.Field, i int) (field, name int) {
	for field, f := range fields {
		count := max(len(f.Names), 1)
		if i < count {
			return field, i
		}

		i -= count
	}

	return -1, -1
}

// resultsText writes a result list after the parameters, with its leading space.
func resultsText(results []Parameter) string {
	if len(results) == 0 {
		return ""
	}

	parts := make([]string, len(results))
	for i, r := range results {
		parts[i] = strings.TrimSpace(r.Name + " " + r.Type)
	}

	if len(results) == 1 && results[0].Name == "" {
		return " " + parts[0]
	}

	return " (" + strings.Join(parts, ", ") + ")"
}

// forwardRefusal is the refusal of a `return f()` whose enclosing function
// would have to lose the result too, which needs propagate.
func forwardRefusal(site analysis.CallSite, decl *ast.FuncDecl) returnRefusal {
	name := declLabel(decl)

	return returnRefusal{
		Pos:    site.Call.Pos(),
		Reason: fmt.Sprintf("the call is returned by %s, so its results cannot be reduced unless %s loses the result too; set propagate to change %s as well", name, name, name),
	}
}

// declLabel returns the name of decl as written in a call: M, T.M or (*T).M.
func declLabel(decl *ast.FuncDecl) string {
	recv := receiverTypeName(decl)
	if recv == "" {
		return decl.Name.Name
	}

	_, ptr := decl.Recv.List[0].Type.(*ast.StarExpr)
	if ptr {
		return "(*" + recv + ")." + decl.Name.Name
	}

	return recv + "." + decl.Name.Name
}

// checkForwardedType refuses the forward ret of a call to callee by w when the
// removed result is an interface in w and a concrete type in callee: the
// forwarded value is then never nil, which callers' checks of it would lose.
func (op *ChangeSignatureOperation) checkForwardedType(ws *pkgtypes.Workspace, callee, w *gotypes.Func, ret *ast.ReturnStmt) {
	from := callee.Signature().Results().At(op.RemovedReturnIndex).Type()
	to := w.Signature().Results().At(op.RemovedReturnIndex).Type()

	if gotypes.IsInterface(to) && !gotypes.IsInterface(from) {
		op.refuse(ws, ret.Pos(), fmt.Sprintf("%s returns a %s as the interface %s, which is never nil, so the result cannot be removed without changing what its callers see", w.Name(), from, to))
	}
}

// planForward rewrites ret, a `return f()` that forwards the one result of f,
// which d's function no longer has: it keeps the call and returns nothing.
// With more results the statement stays as it is. It edits only the return
// keyword and the parentheses around the call, so folds inside the call stay
// apart from it.
func (op *ChangeSignatureOperation) planForward(ws *pkgtypes.Workspace, d *funcDecl, ret *ast.ReturnStmt, n int, plan *pkgtypes.RefactoringPlan) {
	if n > 1 {
		return
	}

	content := d.File.OriginalContent
	off := func(p token.Pos) int { return ws.FileSet.Position(p).Offset }
	call := ast.Unparen(ret.Results[0])
	start, end := off(ret.Pos()), off(ret.End())

	after := ""

	list := d.Decl.Body.List
	if list[len(list)-1] != ret {
		lineStart := strings.LastIndexByte(string(content[:start]), '\n') + 1

		sep := "; "
		if strings.TrimSpace(string(content[lineStart:start])) == "" {
			sep = "\n" + string(content[lineStart:start])
		}

		after = sep + "return"
	}

	edits := []struct {
		start, end int
		text       string
	}{{start, off(call.Pos()), ""}, {off(call.End()), end, after}}

	for _, e := range edits {
		if e.start == e.end && e.text == "" {
			continue
		}

		plan.Changes = append(plan.Changes, pkgtypes.Change{
			File:        d.File.Path,
			Start:       e.start,
			End:         e.end,
			OldText:     string(content[e.start:e.end]),
			NewText:     e.text,
			Fragment:    true,
			Description: fmt.Sprintf("Update return statement in %s", d.Decl.Name.Name),
		})
	}

	addAffected(plan, d.File.Path)
}
