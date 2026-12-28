package navigation

import (
	"go/ast"
	"go/token"
	gotypes "go/types"
)

// uses counts how often the names selected in the package are written.
type uses struct {
	here    map[string]int // with the operand asked about, in the file
	operand map[string]int // with one written like it, in the package
	all     map[string]int // with any
}

// selected counts the selectors of the package's files by the name selected.
func (c *checked) selected(operand ast.Expr) uses {
	out := uses{make(map[string]int), make(map[string]int), make(map[string]int)}
	text := gotypes.ExprString(operand)

	for _, f := range c.files {
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name == marker {
				return true
			}

			out.all[sel.Sel.Name]++

			if sameOperand(sel.X, operand, text) {
				out.operand[sel.Sel.Name]++

				if f == c.file {
					out.here[sel.Sel.Name]++
				}
			}

			return true
		})
	}

	return out
}

// sameOperand reports whether x is written as operand, whose text is given.
func sameOperand(x, operand ast.Expr, text string) bool {
	switch operand.(type) {
	case *ast.Ident:
		id, ok := x.(*ast.Ident)
		return ok && id.Name == text
	case *ast.SelectorExpr:
		sel, ok := x.(*ast.SelectorExpr)
		return ok && gotypes.ExprString(sel) == text
	}

	return false
}

// selector adds what can follow the dot of sel.
func (c *checked) selector(sel *ast.SelectorExpr) error {
	x, isIdent := sel.X.(*ast.Ident)
	if isIdent {
		imported, ok := c.info.Uses[x].(*gotypes.PkgName)
		if ok {
			return c.packageMembers(sel, imported.Imported())
		}

		if c.info.Uses[x] == nil && x.Name != "C" {
			return c.unimportedMembers(sel, x.Name)
		}
	}

	tv, ok := c.info.Types[sel.X]
	if !ok || tv.Type == nil {
		return nil
	}

	if tv.IsType() {
		c.methodExpressions(sel, tv.Type)
		return nil
	}

	c.members(sel, tv.Type)

	return nil
}

// members adds the fields and methods of a value of type t, those of embedded
// types too.
func (c *checked) members(sel *ast.SelectorExpr, t gotypes.Type) {
	expected := c.expect(c.stack)
	counted := c.selected(sel.X)

	for _, name := range memberNames(t) {
		obj, index, _ := gotypes.LookupFieldOrMethod(t, true, c.pkg, name)
		// Nil for a name that two embedded types have.
		if obj == nil || !c.visible(obj) {
			continue
		}

		found := candidate{
			Completion: c.describe(obj),
			fit:        c.fit(obj, expected),
			named:      likeness(name, expected.name),
			distance:   len(index) - 1,
			here:       counted.here[name],
			alike:      counted.operand[name],
			used:       counted.all[name],
		}

		_, method := obj.(*gotypes.Func)

		// A field alone is no statement, unless a value is put in it.
		if expected.statement && method {
			found.fit = fitsExactly
		}

		c.callable(&found.Completion, obj, expected)
		c.add(name, found)
	}
}

// visible reports whether the file can name obj.
func (c *checked) visible(obj gotypes.Object) bool {
	return obj.Exported() || obj.Pkg() == c.pkg
}

// memberNames returns the names of the fields and methods that t and the types
// it embeds declare.
func memberNames(t gotypes.Type) []string {
	var names []string

	seen := make(map[gotypes.Type]bool)
	listed := make(map[string]bool)
	add := func(name string) {
		if !listed[name] && name != "_" {
			listed[name] = true
			names = append(names, name)
		}
	}

	var walk func(t gotypes.Type)

	walk = func(t gotypes.Type) {
		p, ok := t.Underlying().(*gotypes.Pointer)
		if ok {
			t = p.Elem()
		}

		if seen[t] {
			return
		}

		seen[t] = true

		named, ok := gotypes.Unalias(t).(*gotypes.Named)
		if ok {
			for m := range named.Methods() {
				add(m.Name())
			}
		}

		switch u := t.Underlying().(type) {
		case *gotypes.Struct:
			for field := range u.Fields() {
				add(field.Name())

				if field.Embedded() {
					walk(field.Type())
				}
			}
		case *gotypes.Interface:
			for m := range u.Methods() {
				add(m.Name())
			}
		}
	}

	walk(t)

	// Of a type parameter, its constraint's.
	param, ok := gotypes.Unalias(t).(*gotypes.TypeParam)
	if ok {
		walk(param.Constraint())
	}

	return names
}

// methodExpressions adds the methods of the type t, written as T.name.
func (c *checked) methodExpressions(sel *ast.SelectorExpr, t gotypes.Type) {
	expected := c.expect(c.stack)

	_, pointer := t.Underlying().(*gotypes.Pointer)
	if !pointer && !gotypes.IsInterface(t) {
		_, parenthesized := sel.X.(*ast.ParenExpr)
		if parenthesized {
			t = gotypes.NewPointer(t)
		}
	}

	for m := range gotypes.NewMethodSet(t).Methods() {
		obj := m.Obj()
		if !c.visible(obj) {
			continue
		}

		c.add(obj.Name(), candidate{Completion: c.describe(obj), fit: fitsUnknown, named: likeness(obj.Name(), expected.name)})
	}
}

// packageMembers adds what the package imported declares.
func (c *checked) packageMembers(sel *ast.SelectorExpr, imported *gotypes.Package) error {
	scope := imported.Scope()
	// Its declarations are read where it could not be loaded.
	if len(scope.Names()) == 0 {
		return c.declaredIn(imported.Path())
	}

	types := c.inType(c.stack)
	expected := c.expect(c.stack)
	counted := c.selected(sel.X)
	cases := c.switched()

	for _, name := range scope.Names() {
		obj := scope.Lookup(name)
		if !obj.Exported() {
			continue
		}

		_, isType := obj.(*gotypes.TypeName)
		if types && !isType {
			continue
		}

		found := candidate{
			Completion: c.describe(obj), fit: fitsUnknown,
			here: counted.here[name], alike: counted.operand[name], used: counted.all[name],
		}

		if types {
			found.fit = c.typeFit(obj.Type(), cases)
		} else {
			found.fit = c.fit(obj, expected)
			found.named = likeness(name, expected.name)

			_, function := obj.(*gotypes.Func)
			if expected.statement && !function {
				found.fit = fitsPoorly
			}
		}

		c.callable(&found.Completion, obj, expected)
		c.add(name, found)
	}

	return nil
}

// keywordKinds are the kinds of declarations read from syntax.
var keywordKinds = map[token.Token]CompletionKind{
	token.FUNC: FunctionCompletion, token.TYPE: TypeCompletion,
	token.VAR: VariableCompletion, token.CONST: ConstantCompletion,
}
