package refactor

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/analyzers/stmtfacts"
	pkgtypes "github.com/mamaar/gorefactor/pkg/types"
)

// maxFieldsOnOneLine is how many fields the literal at a call keeps on its line.
const maxFieldsOnOneLine = 3

// paramGroup is what group_params does to a declaration: parameters that become
// the fields of a new struct, passed as one parameter.
type paramGroup struct {
	decl    *funcDecl
	old     []Parameter
	grouped []int          // indexes in old
	fields  map[int]string // by index in old
	at      int            // index of param in the new list
	param   Parameter      // its type is the new struct
}

// planGroup declares the struct, changes the signature, and rewrites the body
// and the calls of decl.
func (op *ChangeSignatureOperation) planGroup(ws *pkgtypes.Workspace, idx *analysis.ReferenceIndex, d *funcDecl, fn *gotypes.Func) (*pkgtypes.RefactoringPlan, error) {
	g, err := op.paramGroupOf(d)
	if err != nil {
		return nil, err
	}

	err = op.checkGroupNames(g)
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

	edits := make(nestedEdits)
	unpacked := g.rewriteBody(ws, edits)

	sites := idx.CallSitesOf(fn)
	// A call inside another is shorter, and its text goes into the outer one's.
	slices.SortFunc(sites, func(a, b analysis.CallSite) int {
		return cmp.Or(cmp.Compare(a.Call.End()-a.Call.Pos(), b.Call.End()-b.Call.Pos()), cmp.Compare(a.Call.Pos(), b.Call.Pos()))
	})

	plan := &pkgtypes.RefactoringPlan{Reversible: true, Changes: g.declarationChanges(ws, op.FunctionName, unpacked)}

	for _, site := range sites {
		imports := op.groupCall(ws, g, site, edits)
		plan.Changes = append(plan.Changes, imports...)
	}

	err = op.refusalError()
	if err != nil {
		return nil, err
	}

	for _, changes := range edits {
		plan.Changes = append(plan.Changes, changes...)
	}

	for _, c := range plan.Changes {
		if !slices.Contains(plan.AffectedFiles, c.File) {
			plan.AffectedFiles = append(plan.AffectedFiles, c.File)
		}
	}

	slices.Sort(plan.AffectedFiles)
	op.recordAltered(d.Pkg, receiverTypeName(d.Decl), d.Decl.Name.Name, d.File.Path)
	op.buildImpactAnalysis(ws, plan, d.Decl, len(sites))

	return plan, nil
}

// paramGroupOf reads from the new parameter list which parameters of d to group.
func (op *ChangeSignatureOperation) paramGroupOf(d *funcDecl) (*paramGroup, error) {
	g := &paramGroup{decl: d, old: signatureOf(d.Decl.Type).params, at: -1, fields: make(map[int]string)}

	var kept []Parameter

	for i, p := range op.NewParams {
		switch {
		case slices.ContainsFunc(g.old, func(o Parameter) bool { return paramEqual(o, p) }):
			kept = append(kept, p)
		case g.at < 0:
			g.at, g.param = i, p
		default:
			return nil, fmt.Errorf("group_params: the function has neither the parameter %s %s nor %s %s; only the one for the new struct may be new", g.param.Name, g.param.Type, p.Name, p.Type)
		}
	}

	for i, o := range g.old {
		if len(kept) > 0 && paramEqual(o, kept[0]) {
			kept = kept[1:]
			continue
		}

		g.grouped = append(g.grouped, i)
	}

	if len(kept) > 0 {
		return nil, fmt.Errorf("group_params: the parameters that stay must keep their order")
	}

	if g.at < 0 || len(g.grouped) < 2 {
		return nil, fmt.Errorf("group_params: params must be the current %d parameters with at least two of them replaced by one new parameter, whose type names the new struct", len(g.old))
	}

	if !token.IsIdentifier(g.param.Type) || !token.IsIdentifier(g.param.Name) || g.param.Name == "_" {
		return nil, fmt.Errorf("group_params: the new parameter %q must have a name, and its type %q must be the name of the new struct", g.param.Name, g.param.Type)
	}

	for _, i := range g.grouped {
		p := g.old[i]

		if p.Name == "" || p.Name == "_" {
			return nil, fmt.Errorf("group_params: parameter %d has no name to give its field", i+1)
		}

		if strings.HasPrefix(p.Type, "...") {
			return nil, fmt.Errorf("group_params: the variadic parameter %s cannot be a field; keep it in params", p.Name)
		}

		field := p.Name
		if token.IsExported(g.param.Type) {
			field = exportedField(p.Name)
		}

		for j, other := range g.fields {
			if other == field {
				return nil, fmt.Errorf("group_params: %s and %s would both be the field %s; rename one first", g.old[j].Name, p.Name, field)
			}
		}

		g.fields[i] = field
	}

	return g, nil
}

// initialisms are written in capitals when they start an exported name.
var initialisms = []string{"api", "html", "http", "https", "id", "ip", "json", "sql", "uri", "url", "uuid", "xml"}

func exportedField(name string) string {
	end := strings.IndexFunc(name, func(r rune) bool { return !unicode.IsLower(r) })
	if end < 0 {
		end = len(name)
	}

	if slices.Contains(initialisms, name[:end]) {
		return strings.ToUpper(name[:end]) + name[end:]
	}

	first, size := utf8.DecodeRuneInString(name)

	return string(unicode.ToUpper(first)) + name[size:]
}

// checkGroupNames refuses a struct name that is taken and a parameter name that
// means something else in the function.
func (op *ChangeSignatureOperation) checkGroupNames(g *paramGroup) error {
	d := g.decl

	if typesPkgOf(d.Pkg, d.File).Scope().Lookup(g.param.Type) != nil || gotypes.Universe.Lookup(g.param.Type) != nil {
		return fmt.Errorf("group_params: %s is already declared; choose another name for the struct", g.param.Type)
	}

	if token.IsExported(g.param.Type) {
		for _, f := range g.fields {
			if !token.IsExported(f) {
				return fmt.Errorf("group_params: the field %s of %s would not be exported; rename the parameter first", f, g.param.Type)
			}
		}
	}

	info := d.Pkg.TypesInfo

	var grouped []gotypes.Object
	for _, i := range g.grouped {
		grouped = append(grouped, info.Defs[paramIdent(d.Decl, i)])
	}

	used := false

	ast.Inspect(d.Decl, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || id.Name != g.param.Name {
			return true
		}

		obj := info.ObjectOf(id)
		used = used || obj != nil && !isMember(obj) && !slices.Contains(grouped, obj)

		return true
	})

	if used {
		return fmt.Errorf("group_params: %s already names something in %s; choose another name for the parameter", g.param.Name, op.FunctionName)
	}

	return nil
}

// isMember reports whether obj is a field or method, which only a selector or a
// literal's key names.
func isMember(obj gotypes.Object) bool {
	switch obj := obj.(type) {
	case *gotypes.Var:
		return obj.IsField()
	case *gotypes.Func:
		return obj.Signature().Recv() != nil
	}

	return false
}

// checkUntiedMethod refuses a method whose signature an interface fixes.
func (op *ChangeSignatureOperation) checkUntiedMethod(ws *pkgtypes.Workspace, fn *gotypes.Func) error {
	if fn.Signature().Recv() == nil {
		return nil
	}

	err := stdMethodError("change", fn)
	if err != nil {
		return err
	}

	survey := surveyInterfaces(ws)

	ext, ok := survey.externalInterfaceOf(fn)
	if ok {
		return externalInterfaceError("change", fn, ext)
	}

	satisfied := survey.expansionOf(fn)
	if len(satisfied) > 0 {
		return fmt.Errorf("%s: %s satisfies the interface method %s, and interface methods are not supported", op.subcommandName(), funcLabel(fn), labelsOf(satisfied))
	}

	return nil
}

// rewriteBody makes each use of a grouped parameter read its field. It returns
// the parameters that need a variable instead: a := in the body assigns them,
// and cannot assign a field.
func (g *paramGroup) rewriteBody(ws *pkgtypes.Workspace, edits nestedEdits) (unpacked []int) {
	d := g.decl
	redeclared := make(map[*ast.Ident]bool)

	ast.Inspect(d.Decl.Body, func(n ast.Node) bool {
		define, ok := n.(*ast.AssignStmt)
		if ok && define.Tok == token.DEFINE {
			for _, l := range define.Lhs {
				id, ok := l.(*ast.Ident)
				redeclared[id] = ok
			}
		}

		return true
	})

	for _, i := range g.grouped {
		uses, _ := paramUses(d.Pkg.TypesInfo, d.Decl, paramIdent(d.Decl, i))
		if slices.ContainsFunc(uses, func(id *ast.Ident) bool { return redeclared[id] }) {
			unpacked = append(unpacked, i)
			continue
		}

		for _, id := range uses {
			edits.add(ws, d.File, id.Pos(), id.End(), g.param.Name+"."+g.fields[i], "Replace parameter with its field")
		}
	}

	return unpacked
}

// declarationChanges returns the declaration of the struct, the new parameter
// list and the variables for the unpacked parameters.
func (g *paramGroup) declarationChanges(ws *pkgtypes.Workspace, function string, unpacked []int) []pkgtypes.Change {
	decl, file := g.decl.Decl, g.decl.File
	offset := func(p token.Pos) int { return ws.FileSet.Position(p).Offset }
	types := g.typeTexts(ws)

	var fields strings.Builder
	for _, i := range g.grouped {
		fmt.Fprintf(&fields, "\t%s %s\n", g.fields[i], types[i])
	}

	var (
		kept   []int
		params []string
	)

	for i := range g.old {
		if !slices.Contains(g.grouped, i) {
			kept = append(kept, i)
		}
	}

	for n, i := range kept {
		if n == g.at {
			params = append(params, g.param.Name+" "+g.param.Type)
		}

		text := g.old[i].Name
		// Neighbours of one type share it, as in a, b int.
		if n+1 == len(kept) || n+1 == g.at || types[kept[n+1]] != types[i] {
			text += " " + types[i]
		}

		params = append(params, text)
	}

	if g.at == len(kept) {
		params = append(params, g.param.Name+" "+g.param.Type)
	}

	first := decl.Pos()
	if decl.Doc != nil {
		first = decl.Doc.Pos()
	}

	start, end := offset(decl.Type.Params.Opening)+1, offset(decl.Type.Params.Closing)
	changes := []pkgtypes.Change{
		{
			File: file.Path, Start: offset(first), End: offset(first), Fragment: true,
			NewText:     fmt.Sprintf("// %s holds parameters of %s.\ntype %s struct {\n%s}\n\n", g.param.Type, function, g.param.Type, fields.String()),
			Description: fmt.Sprintf("Declare %s for the grouped parameters", g.param.Type),
		},
		{
			File: file.Path, Start: start, End: end, Fragment: true,
			OldText: string(file.OriginalContent[start:end]), NewText: strings.Join(params, ", "),
			Description: fmt.Sprintf("Update signature of function %s", function),
		},
	}

	if len(unpacked) > 0 {
		var vars strings.Builder
		for _, i := range unpacked {
			fmt.Fprintf(&vars, "\n\t%s := %s.%s", g.old[i].Name, g.param.Name, g.fields[i])
		}

		at := offset(decl.Body.Lbrace) + 1
		changes = append(changes, pkgtypes.Change{
			File: file.Path, Start: at, End: at, NewText: vars.String() + "\n", Fragment: true,
			Description: "Declare variables for the parameters the body redeclares",
		})
	}

	return changes
}

// typeTexts returns the type of each old parameter as the source spells it.
func (g *paramGroup) typeTexts(ws *pkgtypes.Workspace) []string {
	var texts []string

	for _, f := range g.decl.Decl.Type.Params.List {
		start, end := nodeOffsets(ws, f.Type)
		for range max(len(f.Names), 1) {
			texts = append(texts, string(g.decl.File.OriginalContent[start:end]))
		}
	}

	return texts
}

// groupCall edits the arguments of a call to pass the struct, or refuses the
// call. It returns the import the call's file needs for it.
func (op *ChangeSignatureOperation) groupCall(ws *pkgtypes.Workspace, g *paramGroup, site analysis.CallSite, edits nestedEdits) []pkgtypes.Change {
	call, info := site.Call, site.Pkg.TypesInfo
	variadic := strings.HasPrefix(g.old[len(g.old)-1].Type, "...")

	reason := misalignedArgs(call, info, len(g.old), variadic)
	if reason != "" {
		op.refuse(ws, call.Pos(), reason)
		return nil
	}

	order := g.argOrder(len(call.Args))

	runs := slices.DeleteFunc(slices.Clone(order), func(i int) bool { return !stmtfacts.HasCallOrReceive(info, []ast.Node{call.Args[i]}) })
	if !slices.IsSorted(runs) {
		op.refuse(ws, call.Pos(), "the calls in its arguments would run in another order")
		return nil
	}

	if hasCommentOutside(site.File, call.Lparen, call.Rparen, call.Args) {
		op.refuse(ws, call.Pos(), "a comment between the arguments would be lost; move it first")
		return nil
	}

	structType, imports, reason := g.typeIn(ws, site)
	if reason != "" {
		op.refuse(ws, call.Pos(), reason)
		return nil
	}

	var args, fields []string

	for _, i := range order {
		text := edits.text(ws, site.File, call.Args[i].Pos(), call.Args[i].End())

		field, ok := g.fields[i]
		if !ok {
			args = append(args, text)
			continue
		}

		fields = append(fields, field+": "+text)
		if len(fields) < len(g.grouped) {
			continue
		}

		if len(fields) > maxFieldsOnOneLine {
			args = append(args, structType+"{\n"+strings.Join(fields, ",\n")+",\n}")
		} else {
			args = append(args, structType+"{"+strings.Join(fields, ", ")+"}")
		}
	}

	text := strings.Join(args, ", ")
	if call.Ellipsis.IsValid() {
		text += "..."
	}

	edits.add(ws, site.File, call.Lparen+1, call.Rparen, text, fmt.Sprintf("Update call to %s with new signature", op.FunctionName))

	return imports
}

// argOrder returns the indexes of n arguments in the order the new call has them.
func (g *paramGroup) argOrder(n int) []int {
	var order []int

	for i := range n {
		_, grouped := g.fields[i]
		if grouped {
			continue
		}

		if len(order) == g.at {
			order = append(order, g.grouped...)
		}

		order = append(order, i)
	}

	if len(order) <= g.at {
		order = append(order, g.grouped...)
	}

	return order
}

// typeIn returns how the file of site refers to the struct, with the import it
// lacks for that, or why it cannot.
func (g *paramGroup) typeIn(ws *pkgtypes.Workspace, site analysis.CallSite) (name string, imports []pkgtypes.Change, reason string) {
	declared, caller := typesPkgOf(g.decl.Pkg, g.decl.File), typesPkgOf(site.Pkg, site.File)
	if declared == caller {
		return g.param.Type, nil, ""
	}

	if !token.IsExported(g.param.Type) {
		return "", nil, fmt.Sprintf("the call is in another package, which cannot name the unexported %s; choose an exported name", g.param.Type)
	}

	for _, imp := range site.File.AST.Imports {
		if strings.Trim(imp.Path.Value, `"`) != declared.Path() {
			continue
		}

		switch {
		case imp.Name == nil:
			return declared.Name() + "." + g.param.Type, nil, ""
		case imp.Name.Name == ".":
			return g.param.Type, nil, ""
		case imp.Name.Name != "_":
			return imp.Name.Name + "." + g.param.Type, nil, ""
		}
	}

	if !mayImport(caller.Path(), declared.Path()) {
		return "", nil, fmt.Sprintf("the call is in a package that may not import the internal package %s", declared.Path())
	}

	change := GenerateAddImportChange(ws, site.File.Path, "", declared.Path())
	if change == nil {
		return "", nil, "its file cannot import " + declared.Path()
	}

	return declared.Name() + "." + g.param.Type, []pkgtypes.Change{*change}, ""
}

// mayImport reports whether the go tool lets the package importer import target.
func mayImport(importer, target string) bool {
	elems := strings.Split(target, "/")

	i := len(elems) - 1
	for i >= 0 && elems[i] != "internal" {
		i--
	}

	if i < 0 {
		return true
	}

	parent := path.Join(elems[:i]...)

	return parent == "" || importer == parent || strings.HasPrefix(importer, parent+"/")
}

// hasCommentOutside reports whether file has a comment between start and end
// that is in none of nodes.
func hasCommentOutside(file *pkgtypes.File, start, end token.Pos, nodes []ast.Expr) bool {
	return slices.ContainsFunc(file.AST.Comments, func(c *ast.CommentGroup) bool {
		return start < c.Pos() && c.Pos() < end && !slices.ContainsFunc(nodes, func(n ast.Expr) bool { return within(n, c.Pos()) })
	})
}

// nestedEdits collects the edits of each file. One added later may contain
// earlier ones, which its text then has to include.
type nestedEdits map[*pkgtypes.File][]pkgtypes.Change

// text returns the source of file between start and end with the edits in it made.
func (e nestedEdits) text(ws *pkgtypes.Workspace, file *pkgtypes.File, start, end token.Pos) string {
	from, to := ws.FileSet.Position(start).Offset, ws.FileSet.Position(end).Offset
	inside := slices.DeleteFunc(slices.Clone(e[file]), func(c pkgtypes.Change) bool { return c.Start < from || c.End > to })

	slices.SortFunc(inside, func(a, b pkgtypes.Change) int { return cmp.Compare(a.Start, b.Start) })

	var b strings.Builder

	for _, c := range inside {
		b.Write(file.OriginalContent[from:c.Start])
		b.WriteString(c.NewText)

		from = c.End
	}

	b.Write(file.OriginalContent[from:to])

	return b.String()
}

// add replaces the source of file between start and end, and the edits in it, by text.
func (e nestedEdits) add(ws *pkgtypes.Workspace, file *pkgtypes.File, start, end token.Pos, text, description string) {
	from, to := ws.FileSet.Position(start).Offset, ws.FileSet.Position(end).Offset

	e[file] = append(slices.DeleteFunc(e[file], func(c pkgtypes.Change) bool { return from <= c.Start && c.End <= to }), pkgtypes.Change{
		File: file.Path, Start: from, End: to, OldText: string(file.OriginalContent[from:to]), NewText: text,
		Description: description, Fragment: true,
	})
}
