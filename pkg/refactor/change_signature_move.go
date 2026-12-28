package refactor

import (
	"cmp"
	"fmt"
	"go/ast"
	gotypes "go/types"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/analyzers/stmtfacts"
	pkgtypes "github.com/mamaar/gorefactor/pkg/types"
)

// paramOrder returns for each new parameter the index it has in old, when
// updated is old in another order.
func paramOrder(old, updated []Parameter) ([]int, error) {
	order := make([]int, 0, len(updated))

	for _, p := range updated {
		var found []int

		for i, o := range old {
			if paramEqual(o, p) {
				found = append(found, i)
			}
		}

		if len(found) != 1 || slices.Contains(order, found[0]) {
			return nil, fmt.Errorf("move_param: %s %s does not say which parameter it is; give the parameters names of their own", p.Name, p.Type)
		}

		order = append(order, found[0])
	}

	switch {
	case len(order) != len(old):
		return nil, fmt.Errorf("move_param: params must be the current %d parameters in another order", len(old))
	case slices.IsSorted(order):
		return nil, fmt.Errorf("move_param: the parameters are in that order already")
	case strings.HasPrefix(old[len(old)-1].Type, "...") && order[len(order)-1] != len(old)-1:
		return nil, fmt.Errorf("move_param: the variadic parameter must stay last")
	}

	return order, nil
}

// planMove puts the parameters of d in the order of the new list, and the
// arguments of its calls with them.
func (op *ChangeSignatureOperation) planMove(
	ws *pkgtypes.Workspace, idx *analysis.ReferenceIndex, d *funcDecl, fn *gotypes.Func,
) (*pkgtypes.RefactoringPlan, error) {
	old := signatureOf(d.Decl.Type).params

	order, err := paramOrder(old, op.NewParams)
	if err != nil {
		return nil, err
	}

	err = op.checkUntiedMethod(ws, fn)
	if err != nil {
		return nil, err
	}

	if hasCommentOutside(d.File, d.Decl.Type.Params.Pos(), d.Decl.Type.Params.End(), nil) {
		op.refuse(ws, d.Decl.Type.Params.Pos(), "a comment in the parameter list would be lost; move it first")
	}

	for _, u := range idx.NonCallUsesOf(fn) {
		op.refuse(ws, u.Pos, fmt.Sprintf("%s is used as a func value, so its parameters cannot be changed", fn.Name()))
	}

	sites := idx.CallSitesOf(fn)
	// A call inside another is shorter, and its text goes into the outer one's.
	slices.SortFunc(sites, func(a, b analysis.CallSite) int {
		return cmp.Or(cmp.Compare(a.Call.End()-a.Call.Pos(), b.Call.End()-b.Call.Pos()), cmp.Compare(a.Call.Pos(), b.Call.Pos()))
	})

	edits := make(nestedEdits)
	variadic := strings.HasPrefix(old[len(old)-1].Type, "...")

	for _, site := range sites {
		op.reorderCall(ws, site, order, variadic, edits)
	}

	err = op.refusalError()
	if err != nil {
		return nil, err
	}

	start := ws.FileSet.Position(d.Decl.Type.Params.Opening).Offset + 1
	end := ws.FileSet.Position(d.Decl.Type.Params.Closing).Offset
	plan := &pkgtypes.RefactoringPlan{Reversible: true, Changes: []pkgtypes.Change{{
		File: d.File.Path, Start: start, End: end, Fragment: true,
		OldText: string(d.File.OriginalContent[start:end]), NewText: paramList(ws, d, order),
		Description: fmt.Sprintf("Update signature of function %s", op.FunctionName),
	}}}

	for _, changes := range edits {
		plan.Changes = append(plan.Changes, changes...)
	}

	for _, c := range plan.Changes {
		if !slices.Contains(plan.AffectedFiles, c.File) {
			plan.AffectedFiles = append(plan.AffectedFiles, c.File)
		}
	}

	op.recordAltered(d.Pkg, receiverTypeName(d.Decl), d.Decl.Name.Name, d.File.Path)
	op.buildImpactAnalysis(ws, plan, d.Decl, len(sites))

	return plan, nil
}

// paramList writes the parameters of d in order, neighbours of one type sharing it.
func paramList(ws *pkgtypes.Workspace, d *funcDecl, order []int) string {
	var names, typeTexts []string

	for _, f := range d.Decl.Type.Params.List {
		start, end := nodeOffsets(ws, f.Type)
		text := string(d.File.OriginalContent[start:end])

		if len(f.Names) == 0 {
			names, typeTexts = append(names, ""), append(typeTexts, text)
		}

		for _, n := range f.Names {
			names, typeTexts = append(names, n.Name), append(typeTexts, text)
		}
	}

	params := make([]string, len(order))

	for n, i := range order {
		switch {
		case names[i] == "":
			params[n] = typeTexts[i]
		case n+1 < len(order) && typeTexts[order[n+1]] == typeTexts[i]:
			params[n] = names[i]
		default:
			params[n] = names[i] + " " + typeTexts[i]
		}
	}

	return strings.Join(params, ", ")
}

// reorderCall puts the arguments of a call in order, or refuses the call.
func (op *ChangeSignatureOperation) reorderCall(
	ws *pkgtypes.Workspace, site analysis.CallSite, order []int, variadic bool, edits nestedEdits,
) {
	call, info := site.Call, site.Pkg.TypesInfo
	if info.Types[call.Fun].Type == nil && site.Pkg.ExternalTestTypesInfo != nil {
		info = site.Pkg.ExternalTestTypesInfo
	}

	reason := misalignedArgs(call, info, len(order), variadic)
	if reason != "" {
		op.refuse(ws, call.Pos(), reason)
		return
	}

	// A variadic parameter stays last, and may get no argument.
	fixed := order
	if variadic {
		fixed = order[:len(order)-1]
	}

	if runsInAnotherOrder(info, call.Args, fixed) {
		op.refuse(ws, call.Pos(), "a call in its arguments would run in another order")
		return
	}

	if hasCommentOutside(site.File, call.Lparen, call.Rparen, call.Args) {
		op.refuse(ws, call.Pos(), "a comment between the arguments would be lost; move it first")
		return
	}

	args := make([]string, 0, len(call.Args))
	for _, i := range fixed {
		args = append(args, edits.text(ws, site.File, call.Args[i].Pos(), call.Args[i].End()))
	}

	for _, extra := range call.Args[len(fixed):] {
		args = append(args, edits.text(ws, site.File, extra.Pos(), extra.End()))
	}

	text := strings.Join(args, ", ")
	if call.Ellipsis.IsValid() {
		text += "..."
	}

	edits.add(ws, site.File, call.Lparen+1, call.Rparen, text, fmt.Sprintf("Update call to %s with new signature", op.FunctionName))
}

// runsInAnotherOrder reports whether order swaps a call or a receive with an
// argument that is no constant.
func runsInAnotherOrder(info *gotypes.Info, args []ast.Expr, order []int) bool {
	runs := func(i int) bool { return stmtfacts.HasCallOrReceive(info, []ast.Node{args[i]}) }
	constant := func(i int) bool { return info.Types[args[i]].Value != nil }

	for n, i := range order {
		for _, j := range order[n+1:] {
			if i > j && (runs(i) && !constant(j) || runs(j) && !constant(i)) {
				return true
			}
		}
	}

	return false
}
