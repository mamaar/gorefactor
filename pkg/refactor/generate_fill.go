package refactor

import (
	"cmp"
	"go/ast"
	"go/constant"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ast/inspector"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// FillStruct gives every field of the innermost struct literal at offset of the
// file at path a value: the variable in scope that has its name and type, or
// the zero value.
func (e *DefaultEngine) FillStruct(ws *types.Workspace, path string, offset int) (*types.RefactoringPlan, error) {
	g := e.generator(ws)

	ev, found, err := g.at(path, offset)
	if err != nil {
		return nil, err
	}

	lit, _, ok := last[*ast.CompositeLit](found)
	if !ok {
		return nil, refuseGenerating("there is no literal here")
	}

	fields, why := missingFields(ev.info, ev.typesPkg.Path(), lit)
	if why != "" {
		return nil, refuseGenerating("%s", why)
	}

	fields, err = withoutTooNew(ev.typesPkg, fields)
	if err != nil {
		return nil, err
	}

	if len(fields) == 0 {
		return nil, refuseGenerating("the fields without a value need a later version of Go than the module is at")
	}

	imports := g.importsOf(ev.pkg, ev.file)
	scope := ev.typesPkg.Scope().Innermost(lit.Lbrace)

	var values []string

	for _, field := range fields {
		value := variableFor(scope, lit, field)
		if value == "" {
			value, err = zeroValue(field.Type(), imports)
			if err != nil {
				return nil, err
			}
		}

		values = append(values, field.Name()+": "+value)
	}

	at, indent, ownLine := g.ownLine(ev.file, g.offset(lit.Rbrace))

	switch {
	case ownLine:
		g.insert(ev.file, at, indent+"\t"+strings.Join(values, ",\n"+indent+"\t")+",\n", "Fill the struct")
	case len(lit.Elts) == 0:
		g.insert(ev.file, at, "\n"+strings.Join(values, ",\n")+",\n", "Fill the struct")
	default:
		g.insert(ev.file, g.offset(lit.Elts[len(lit.Elts)-1].End()), ", "+strings.Join(values, ", "), "Fill the struct")
	}

	return g.plan("filling the struct")
}

// missingFields returns the fields that lit leaves out and code of the package
// own can write, or why there is nothing to fill.
func missingFields(info *gotypes.Info, own string, lit *ast.CompositeLit) (missing []*gotypes.Var, why string) {
	t := info.TypeOf(lit)
	if t == nil {
		return nil, "the type of the literal is not known"
	}

	// The & is left out of the elements of a literal of pointers.
	if ptr, isPointer := t.Underlying().(*gotypes.Pointer); isPointer {
		t = ptr.Elem()
	}

	structure, ok := t.Underlying().(*gotypes.Struct)
	if !ok {
		return nil, "the literal is of no struct"
	}

	given := map[string]bool{}

	for _, elt := range lit.Elts {
		kv, keyed := elt.(*ast.KeyValueExpr)
		if !keyed {
			return nil, "the literal gives values without the names of their fields"
		}

		if key, isName := kv.Key.(*ast.Ident); isName {
			given[key.Name] = true
		}
	}

	for field := range structure.Fields() {
		if !given[field.Name()] && field.Name() != "_" && (field.Exported() || field.Pkg().Path() == own) {
			missing = append(missing, field)
		}
	}

	if len(missing) == 0 {
		return nil, "every field that can be written here has a value"
	}

	return missing, ""
}

// variableFor returns the variable visible at lit that is named like field and
// can be its value, or "".
func variableFor(scope *gotypes.Scope, lit *ast.CompositeLit, field *gotypes.Var) string {
	for s := scope; s != nil && s.Parent() != gotypes.Universe; s = s.Parent() {
		// The names of the package and of the file are no likely values.
		if s.Parent() != nil && s.Parent().Parent() == gotypes.Universe {
			break
		}

		for _, name := range s.Names() {
			v, ok := s.Lookup(name).(*gotypes.Var)
			if ok && strings.EqualFold(name, field.Name()) && v.Pos() < lit.Pos() && gotypes.AssignableTo(v.Type(), field.Type()) {
				return name
			}
		}
	}

	return ""
}

// FillSwitch adds the cases that the innermost switch at offset of the file at
// path lacks: the constants of its type, or the types of the workspace that
// implement it.
func (e *DefaultEngine) FillSwitch(ws *types.Workspace, path string, offset int) (*types.RefactoringPlan, error) {
	g := e.generator(ws)

	ev, found, err := g.at(path, offset)
	if err != nil {
		return nil, err
	}

	for _, c := range slices.Backward(found) {
		switch s := c.Node().(type) {
		case *ast.SwitchStmt:
			return g.fillValues(ev, s)
		case *ast.TypeSwitchStmt:
			return g.fillTypes(ev, c, s)
		}
	}

	return nil, refuseGenerating("there is no switch here")
}

// addCases writes cases before the default of body, or at its end.
func (g *generator) addCases(ev *evaluator, body *ast.BlockStmt, cases []string) (*types.RefactoringPlan, error) {
	if len(cases) == 0 {
		return nil, refuseGenerating("the switch has every case")
	}

	before := g.offset(body.Rbrace)

	for _, s := range body.List {
		if clause, ok := s.(*ast.CaseClause); ok && clause.List == nil {
			before = g.offset(clause.Pos())
		}
	}

	at, indent, ownLine := g.ownLine(ev.file, before)

	text := indent + "case " + strings.Join(cases, ":\n"+indent+"case ") + ":\n"
	if !ownLine {
		text = "\n" + text
	}

	g.insert(ev.file, at, text, "Fill the switch")

	return g.plan("filling the switch")
}

// missingConstants returns the constants of the type switched on that s has no
// case for and code of the package own can write, one for each value, or why
// there are none.
func missingConstants(info *gotypes.Info, own string, s *ast.SwitchStmt) (missing []*gotypes.Const, why string) {
	if s.Tag == nil {
		return nil, "the switch has no value to have cases for"
	}

	named, ok := gotypes.Unalias(info.TypeOf(s.Tag)).(*gotypes.Named)
	if !ok || named.Obj().Pkg() == nil {
		return nil, "the value switched on is of no named type"
	}

	var covered []constant.Value

	for _, stmt := range s.Body.List {
		for _, e := range stmt.(*ast.CaseClause).List {
			if v := info.Types[e].Value; v != nil {
				covered = append(covered, v)
			}
		}
	}

	of := named.Obj().Pkg()

	var constants []*gotypes.Const

	for _, name := range of.Scope().Names() {
		c, ok := of.Scope().Lookup(name).(*gotypes.Const)
		if ok && name != "_" && gotypes.Identical(c.Type(), named) && (c.Exported() || of.Path() == own) {
			constants = append(constants, c)
		}
	}

	// In the order they are declared.
	slices.SortFunc(constants, func(a, b *gotypes.Const) int { return cmp.Compare(a.Pos(), b.Pos()) })

	for _, c := range constants {
		if !slices.ContainsFunc(covered, func(v constant.Value) bool { return constant.Compare(v, token.EQL, c.Val()) }) {
			covered = append(covered, c.Val())
			missing = append(missing, c)
		}
	}

	if len(missing) == 0 {
		return nil, "the switch has every case"
	}

	return missing, ""
}

func (g *generator) fillValues(ev *evaluator, s *ast.SwitchStmt) (*types.RefactoringPlan, error) {
	missing, why := missingConstants(ev.info, ev.typesPkg.Path(), s)
	if why != "" {
		return nil, refuseGenerating("%s", why)
	}

	imports := g.importsOf(ev.pkg, ev.file)

	var cases []string

	for _, c := range missing {
		name := c.Name()
		if q := imports.qualifier(c.Pkg()); q != "" {
			name = q + "." + name
		}

		cases = append(cases, name)
	}

	return g.addCases(ev, s.Body, cases)
}

// switchedInterface returns the interface whose types s switches over, or why
// its types cannot be listed for code of the package own.
func switchedInterface(info *gotypes.Info, own string, s *ast.TypeSwitchStmt) (named *gotypes.Named, why string) {
	var asserted *ast.TypeAssertExpr

	switch assign := s.Assign.(type) {
	case *ast.ExprStmt:
		asserted, _ = ast.Unparen(assign.X).(*ast.TypeAssertExpr)
	case *ast.AssignStmt:
		asserted, _ = ast.Unparen(assign.Rhs[0]).(*ast.TypeAssertExpr)
	}

	if asserted == nil {
		return nil, "the switch asserts no value"
	}

	named, ok := gotypes.Unalias(info.TypeOf(asserted.X)).(*gotypes.Named)
	if !ok || !gotypes.IsInterface(named) || named.Underlying().(*gotypes.Interface).NumMethods() == 0 {
		return nil, "the types of an interface without a name or methods are not listed"
	}

	return named, ""
}

// CanFill reports whether the literal or the switch of file whose brace is at
// lbrace lacks what FillStruct or FillSwitch would write, as far as the types
// of its own package tell. own is the import path of that package, and
// implemented reports whether a type of the workspace has all the methods.
func CanFill(
	info *gotypes.Info, own string, file *ast.File, lbrace token.Pos, implemented func(methods []string) bool,
) bool {
	found := false

	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CompositeLit:
			if n.Lbrace == lbrace {
				_, why := missingFields(info, own, n)
				found = why == ""
			}
		case *ast.SwitchStmt:
			if n.Body.Lbrace == lbrace {
				_, why := missingConstants(info, own, n)
				found = why == ""
			}
		case *ast.TypeSwitchStmt:
			if n.Body.Lbrace == lbrace {
				named, why := switchedInterface(info, own, n)
				if why != "" {
					break
				}

				var methods []string
				for m := range named.Underlying().(*gotypes.Interface).Methods() {
					methods = append(methods, m.Name())
				}

				found = implemented(methods)
			}
		}

		return !found
	})

	return found
}

func (g *generator) fillTypes(ev *evaluator, c inspector.Cursor, s *ast.TypeSwitchStmt) (*types.RefactoringPlan, error) {
	named, why := switchedInterface(ev.info, ev.typesPkg.Path(), s)
	if why != "" {
		return nil, refuseGenerating("%s", why)
	}

	var covered []gotypes.Type

	for _, stmt := range s.Body.List {
		for _, e := range stmt.(*ast.CaseClause).List {
			if t := ev.info.TypeOf(e); t != nil {
				covered = append(covered, t)
			}
		}
	}

	g.parser.EnsureAllTypeChecked(g.ws)

	view := &analysis.View{Workspace: g.ws, Parser: g.parser}
	imports := g.importsOf(ev.pkg, ev.file)

	var cases []string

	for _, r := range Subtypes(view, named.Origin(), "") {
		t, ok := r.Type.Type().(*gotypes.Named)
		if !ok || gotypes.IsInterface(t) || t.TypeParams().Len() > 0 || r.Type.Parent() != r.Type.Pkg().Scope() {
			continue
		}

		var of gotypes.Type = t
		if r.PointerReceiver {
			of = gotypes.NewPointer(t)
		}

		if slices.ContainsFunc(covered, func(had gotypes.Type) bool { return gotypes.TypeString(had, nil) == gotypes.TypeString(of, nil) }) {
			continue
		}

		// What this file cannot name or import is left out.
		if nameable(of, imports) != nil || strings.HasSuffix(g.ws.FileSet.Position(r.Type.Pos()).Filename, "_test.go") && !strings.HasSuffix(ev.file.Path, "_test.go") {
			continue
		}

		if r.Type.Pkg().Path() != ev.typesPkg.Path() {
			one := &interfaceImports{ws: g.ws, target: ev.pkg, names: map[string]string{r.Type.Pkg().Path(): r.Type.Pkg().Name()}}
			if checkImports(g.ws, one) != nil {
				continue
			}
		}

		cases = append(cases, gotypes.TypeString(of, imports.qualifier))
	}

	slices.Sort(cases)

	return g.addCases(ev, s.Body, cases)
}
