package navigation

import (
	"go/ast"
	"go/token"
	gotypes "go/types"
	"go/version"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// keywords adds those of words that match.
func (q *completion) keywords(words ...string) {
	q.keywordsAt(ofKeyword, words...)
}

func (q *completion) keywordsAt(distance int, words ...string) {
	for _, word := range words {
		q.add(word, candidate{Kind: KeywordCompletion, fit: fitsUnknown, distance: distance})
	}
}

// gather adds what can be written at the marker.
func (c *checked) gather() error {
	if c.stack == nil {
		// A clause of a switch or select being started reads as nothing else.
		c.keywords("case", "default", "else")
		return nil
	}

	id, _ := c.stack[len(c.stack)-1].(*ast.Ident)

	switch parent := c.stack[len(c.stack)-2].(type) {
	case *ast.File:
		if parent.Name == id {
			c.packageClauses()
			return nil
		}
	case *ast.SelectorExpr:
		if parent.Sel == id {
			return c.selector(parent)
		}
	case *ast.BranchStmt:
		c.labels()
		return nil
	}

	if c.namesSomethingNew(id) {
		return nil
	}

	return c.names()
}

// namesSomethingNew reports whether id is where a declaration is named.
func (c *checked) namesSomethingNew(id *ast.Ident) bool {
	switch p := c.stack[len(c.stack)-2].(type) {
	case *ast.FuncDecl:
		return p.Name == id
	case *ast.TypeSpec:
		return p.Name == id
	case *ast.ValueSpec:
		return slices.Contains(p.Names, id)
	case *ast.Field:
		return slices.Contains(p.Names, id)
	case *ast.ImportSpec, *ast.LabeledStmt:
		return true
	case *ast.AssignStmt:
		// One of several names being declared.
		return p.Tok == token.DEFINE && len(p.Lhs) > 1 && slices.Contains(p.Lhs, ast.Expr(id))
	}

	return false
}

func (c *checked) labels() {
	for _, n := range c.stack {
		labeled, ok := n.(*ast.LabeledStmt)
		if ok {
			c.add(labeled.Label.Name, candidate{Kind: KeywordCompletion, Detail: "label"})
		}
	}
}

// inType reports whether only a type can stand at the end of stack.
func (c *checked) inType(stack []ast.Node) bool {
	for i := len(stack) - 1; i > 0; i-- {
		n := stack[i]

		switch p := stack[i-1].(type) {
		case *ast.Field:
			return p.Type == n
		case *ast.ValueSpec:
			return p.Type == n
		case *ast.TypeSpec:
			return p.Type == n
		case *ast.ArrayType:
			return p.Elt == n
		case *ast.MapType, *ast.ChanType:
			return true
		case *ast.CompositeLit:
			return p.Type == n
		case *ast.TypeAssertExpr:
			return p.Type == n
		case *ast.CaseClause:
			if i < 3 {
				return false
			}

			_, ok := stack[i-3].(*ast.TypeSwitchStmt)

			return ok
		case *ast.StarExpr, *ast.ParenExpr, *ast.Ellipsis:
			continue
		case *ast.SelectorExpr:
			if p.Sel != n {
				return false
			}
		case *ast.IndexExpr:
			// The argument of a generic type or function.
			if p.Index != n {
				return false
			}

			_, generic := underlying(c.typeOf(p.X)).(*gotypes.Signature)

			return generic || c.info.Types[p.X].IsType()
		default:
			return false
		}
	}

	return false
}

// names adds what a name alone can stand for.
func (c *checked) names() error {
	types := c.inType(c.stack)
	expected := c.expect(c.stack)

	if !types {
		keyed := c.fieldKeys()
		if keyed {
			return nil
		}
	}

	declared := c.localUses()
	seen := map[string]bool{"_": true, "init": true, marker: true}
	depth := 0

	inner := c.pkg.Scope().Innermost(c.pos)
	if inner == nil {
		inner = c.pkg.Scope()
	}

	for scope := inner; scope != nil; scope = scope.Parent() {
		for _, name := range scope.Names() {
			// What is declared further on in a function is not seen yet.
			_, obj := inner.LookupParent(name, c.pos)

			if seen[name] || obj == nil || obj != scope.Lookup(name) {
				continue
			}

			seen[name] = true

			c.object(obj, scope, depth, types, expected, declared)
		}

		depth++
	}

	if !types && expected.want != nil && !expected.called {
		c.funcLiteral(expected.want)
	}

	c.expressionKeywords(types, expected)

	return c.unimportedPackages(seen, expected)
}

// localUses counts the uses of each name in the file, which orders what is
// otherwise alike.
func (c *checked) localUses() map[string]int {
	uses := make(map[string]int)

	ast.Inspect(c.file, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if ok {
			uses[id.Name]++
		}

		return true
	})

	return uses
}

func (c *checked) object(
	obj gotypes.Object, scope *gotypes.Scope, depth int, types bool, expected expectation, uses map[string]int,
) {
	name := obj.Name()
	found := candidate{Completion: c.describe(obj)}
	_, found.builtin = obj.(*gotypes.Builtin)

	switch {
	case scope == gotypes.Universe && types:
		// The package may declare more types than a list holds.
		found.distance = ofPackage - 1
	case scope == gotypes.Universe:
		found.distance = ofUniverse
	case scope == c.pkg.Scope():
		found.distance, found.used = ofPackage, uses[name]
	case scope.Parent() == c.pkg.Scope(): // the file's
		found.distance = ofImport
	default:
		found.distance = depth
		found.later = c.fset.Position(obj.Pos()).Offset
	}

	_, isType := obj.(*gotypes.TypeName)
	_, isPackage := obj.(*gotypes.PkgName)

	switch {
	case types && !isType && !isPackage:
		return
	case types:
		found.fit = fitsUnknown
		if isType {
			found.fit = c.typeFit(obj.Type(), c.switched())
		}
	default:
		found.fit = c.fit(obj, expected)
		found.named = likeness(name, expected.name)
	}

	// A function nothing can follow is of no use in a statement.
	if expected.statement && !isPackage {
		_, constant := obj.(*gotypes.Const)
		if constant || isType {
			found.fit = fitsPoorly
		}
	}

	c.callable(&found.Completion, obj, expected)
	c.add(name, found)
}

// funcLiteral adds a literal for a wanted function.
func (c *checked) funcLiteral(want gotypes.Type) {
	sig, ok := want.Underlying().(*gotypes.Signature)
	if !ok {
		return
	}

	text := "func" + strings.TrimPrefix(gotypes.TypeString(sig, c.qualifier()), "func") + " {}"
	found := candidate{
		Kind: LiteralCompletion, Label: text, Text: text, Snippet: escaped(strings.TrimSuffix(text, "}")) + "$0}",
		fit: fitsExactly, distance: ofLiteral,
	}
	c.add("func", found)
}

func (c *checked) expressionKeywords(types bool, expected expectation) {
	switch {
	case types:
		c.keywordsAt(ofUniverse+1, "chan", "func", "interface", "map", "struct")
		return
	case c.prefix == "":
		return
	}

	// Rarer than the predeclared names they would come before.
	c.keywordsAt(ofUniverse+1, "func", "map", "chan", "struct", "interface")

	// A statement starts with the name alone.
	var loop, clauses, body bool

	for _, n := range c.stack {
		switch n.(type) {
		case *ast.FuncDecl, *ast.FuncLit:
			loop, clauses, body = false, false, true
		case *ast.ForStmt, *ast.RangeStmt:
			loop = true
		case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			clauses = true
		}
	}

	_, alone := c.stack[len(c.stack)-2].(*ast.ExprStmt)
	if !alone {
		if expected.ranged {
			return
		}

		if c.inRangeClause() {
			c.keywords("range")
		}

		return
	}

	if !body {
		return
	}

	c.keywords("defer", "for", "go", "goto", "if", "return", "select", "switch", "var", "const", "type")

	if loop {
		c.keywords("continue")
	}

	if loop || clauses {
		c.keywords("break")
	}

	if clauses {
		c.keywords("case", "default", "fallthrough")
	}
}

func (c *checked) inRangeClause() bool {
	if len(c.stack) < 3 {
		return false
	}

	assign, ok := c.stack[len(c.stack)-2].(*ast.AssignStmt)
	if !ok {
		return false
	}

	_, ok = c.stack[len(c.stack)-3].(*ast.ForStmt)

	return ok && len(assign.Rhs) == 1
}

// fieldKeys adds the fields not yet set when the marker is where the key of a
// struct literal goes, and reports whether nothing else can stand there.
func (c *checked) fieldKeys() (only bool) {
	n := len(c.stack)
	id := c.stack[n-1]
	at := n - 2

	kv, keyed := c.stack[at].(*ast.KeyValueExpr)
	if keyed {
		if kv.Key != id {
			return false
		}

		id, at = kv, at-1
	}

	lit, ok := c.stack[at].(*ast.CompositeLit)
	if !ok || lit.Type == id {
		return false
	}

	t := c.typeOf(lit)
	if t == nil {
		return false
	}

	p, ok := t.Underlying().(*gotypes.Pointer)
	if ok {
		t = p.Elem()
	}

	_, ok = t.Underlying().(*gotypes.Struct)
	if !ok {
		return false
	}

	set := make(map[string]bool)
	others, unkeyed := false, false

	for _, elt := range lit.Elts {
		if elt == id {
			continue
		}

		other, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			unkeyed = true
			continue
		}

		others = true

		key, ok := other.Key.(*ast.Ident)
		if ok {
			set[key.Name] = true
		}
	}

	if unkeyed {
		return false
	}

	c.keys(t, set)

	return keyed || others
}

// promotedKeys is the release from which a literal can set embedded types'
// fields by their names.
const promotedKeys = "go1.27"

// keys adds the fields of t that are not set.
func (c *checked) keys(t gotypes.Type, set map[string]bool) {
	follows := strings.HasPrefix(strings.TrimLeft(string(c.content[c.end:]), " \t"), ":")
	promoted := version.Compare(analysis.PackageGoVersion(c.view.Workspace, c.dir), promotedKeys) >= 0

	for order, name := range memberNames(t) {
		obj, index, _ := gotypes.LookupFieldOrMethod(t, false, c.pkg, name)

		field, ok := obj.(*gotypes.Var)
		if !ok || set[name] || !c.visible(field) || len(index) > 1 && !promoted {
			continue
		}

		text := name
		if !follows {
			text += ": "
		}

		c.add(name, candidate{
			Kind: FieldCompletion, Text: text, Detail: c.typeString(field.Type()), Declared: c.docPlace(field),
			distance: ofKey, later: -order - len(index)*1000,
		})
	}
}

// packageClauses adds the names the file's package can have.
func (q *completion) packageClauses() {
	dir := filepath.Dir(q.path)
	m := q.s.n.moduleOf(q.path)

	var names []string

	if m != nil {
		for _, f := range m.set.Sources().Dir(dir) {
			if f.Path != q.path && f.AST != nil && f.AST.Name != nil && f.AST.Name.Name != "_" {
				names = append(names, strings.TrimSuffix(f.AST.Name.Name, "_test"))
			}
		}
	}

	if len(names) == 0 {
		base := filepath.Base(dir)

		_, err := strconv.Atoi(base)
		if err != nil && !strings.ContainsFunc(base, func(r rune) bool { return !isNameRune(r) }) {
			names = []string{base}
		}
	}

	slices.Sort(names)

	for _, name := range slices.Compact(names) {
		q.add(name, candidate{Kind: PackageCompletion})

		if strings.HasSuffix(q.path, "_test.go") {
			q.add(name+"_test", candidate{Kind: PackageCompletion, distance: 1})
		}
	}
}

// typeSwitched is the interface a type switch or assertion is on, and the
// types its other clauses name.
type typeSwitched struct {
	of    *gotypes.Interface // nil outside one
	named []gotypes.Type
}

// switched says what a type at the marker is asserted of.
func (c *checked) switched() typeSwitched {
	var out typeSwitched

	of := func(x ast.Expr) {
		out.of, _ = underlying(c.typeOf(x)).(*gotypes.Interface)
	}

	for i := len(c.stack) - 1; i > 0; i-- {
		switch p := c.stack[i].(type) {
		case *ast.TypeAssertExpr:
			of(p.X)
			return out
		case *ast.TypeSwitchStmt:
			var assert ast.Expr

			switch a := p.Assign.(type) {
			case *ast.ExprStmt:
				assert = a.X
			case *ast.AssignStmt:
				if len(a.Rhs) == 1 {
					assert = a.Rhs[0]
				}
			}

			x, ok := assert.(*ast.TypeAssertExpr)
			if ok {
				of(x.X)
			}

			for _, clause := range p.Body.List {
				cc, ok := clause.(*ast.CaseClause)
				if !ok {
					continue
				}

				for _, listed := range cc.List {
					t := c.typeOf(listed)
					if t != nil {
						out.named = append(out.named, t)
					}
				}
			}

			return out
		}
	}

	return out
}

// typeFit says how well t, or a pointer to it, suits a case or assertion of s.
func (c *checked) typeFit(t gotypes.Type, s typeSwitched) int {
	if s.of == nil {
		return fitsUnknown
	}

	pointer := gotypes.NewPointer(t)
	listed := slices.ContainsFunc(s.named, func(n gotypes.Type) bool {
		return gotypes.Identical(n, t) || gotypes.Identical(n, pointer)
	})

	switch {
	case listed:
		return fitsPoorly
	case s.of.Empty():
		return fitsUnknown
	case gotypes.Implements(t, s.of) || !gotypes.IsInterface(t) && gotypes.Implements(pointer, s.of):
		return fitsExactly
	}

	return fitsPoorly
}
