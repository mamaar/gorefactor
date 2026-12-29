package lsp

// What rules a refactoring out by syntax alone. Each rule refuses only what
// the planner would refuse too.

import (
	"go/ast"
	"go/constant"
	"go/token"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// packageFiles returns the files of the package of the selection, its own as
// selected, without those of an external test.
func (at *selected) packageFiles() []*ast.File {
	files := []*ast.File{at.file}

	for _, f := range at.siblings {
		if f.Path != at.path && f.AST != nil && f.AST.Name != nil && f.AST.Name.Name == at.file.Name.Name {
			files = append(files, f.AST)
		}
	}

	return files
}

// funcDecls returns what the package of the selection declares under name:
// functions, or methods with method.
func (at *selected) funcDecls(name string, method bool) []*ast.FuncDecl {
	var out []*ast.FuncDecl

	for _, f := range at.packageFiles() {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if ok && fn.Name.Name == name && (fn.Recv != nil) == method {
				out = append(out, fn)
			}
		}
	}

	return out
}

// hasMethods reports whether a file that is no test declares a method on the
// type called name.
func (at *selected) hasMethods(name string) bool {
	return slices.ContainsFunc(at.siblings, func(f *analysis.SourceFile) bool {
		return f.AST != nil && !strings.HasSuffix(f.Name, "_test.go") && len(declaredMethodNames(f.AST, name)) > 0
	}) || len(at.siblings) == 0
}

// variableUses is what the file does with a local variable.
type variableUses struct {
	reads    []*ast.Ident
	keys     int // uses that may be the name of a field
	assigned bool
}

// usesOf finds the uses within root of the variable that of names.
func usesOf(root ast.Node, of *ast.Ident) variableUses {
	var u variableUses

	obj := of.Obj
	declares := func(id *ast.Ident) bool { return id.Pos() == obj.Pos() }
	notRead := map[*ast.Ident]bool{}

	ast.Inspect(root, func(n ast.Node) bool {
		for _, id := range writtenBy(n) {
			if id.Obj == obj && !declares(id) {
				notRead[id], u.assigned = true, true
			}
		}

		switch n := n.(type) {
		case *ast.KeyValueExpr:
			id, ok := ast.Unparen(n.Key).(*ast.Ident)
			if ok && id.Obj == obj {
				notRead[id] = true
				u.keys++
			}
		case *ast.Ident:
			if n.Obj == obj && !notRead[n] && !declares(n) {
				u.reads = append(u.reads, n)
			}
		}

		return true
	})

	return u
}

// writtenBy returns the names that n writes or takes the address of, its
// declaration of one included.
func writtenBy(n ast.Node) []*ast.Ident {
	var written []ast.Expr

	switch n := n.(type) {
	case *ast.AssignStmt:
		written = n.Lhs
	case *ast.IncDecStmt:
		written = []ast.Expr{n.X}
	case *ast.UnaryExpr:
		if n.Op == token.AND {
			written = []ast.Expr{n.X}
		}
	case *ast.RangeStmt:
		if n.Tok == token.ASSIGN {
			written = []ast.Expr{n.Key, n.Value}
		}
	}

	var out []*ast.Ident

	for _, e := range written {
		if id, ok := ast.Unparen(e).(*ast.Ident); ok {
			out = append(out, id)
		}
	}

	return out
}

// assignedIn returns, by where they are declared, the variables that root gives
// another value, or takes the address of.
func assignedIn(root ast.Node) map[token.Pos]bool {
	out := map[token.Pos]bool{}

	ast.Inspect(root, func(n ast.Node) bool {
		for _, id := range writtenBy(n) {
			if id.Obj != nil && id.Pos() != id.Obj.Pos() {
				out[id.Obj.Pos()] = true
			}
		}

		return true
	})

	return out
}

// keepsVariable reports whether the planner would refuse to inline the variable
// that name declares in the function around path.
func (at *selected) keepsVariable(name *ast.Ident, path []ast.Node) bool {
	_, i, ok := innermost[*ast.FuncDecl](path)
	if !ok {
		return false
	}

	fn := path[i]
	uses := usesOf(fn, name)

	if uses.assigned || len(uses.reads)+uses.keys == 0 {
		return true
	}

	value, next, ok := declaration(fn, name)
	if !ok {
		return false
	}

	calls, reads, creates := at.effects(fn, value)
	if (calls || creates) && len(uses.reads) > 1 {
		return true
	}

	// What the value is may change after the next statement.
	return (calls || reads) && slices.ContainsFunc(uses.reads, func(use *ast.Ident) bool {
		return next == nil || use.Pos() < next.Pos() || next.End() <= use.Pos()
	})
}

// declaration returns the value name is declared with in root, and the
// statement that runs next, nil when the declaration is not the last one of its
// statement or nothing follows.
func declaration(root ast.Node, name *ast.Ident) (value ast.Expr, next ast.Stmt, ok bool) {
	var stack []ast.Node

	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}

		var stmt ast.Stmt

		last := true

		switch s := n.(type) {
		case *ast.AssignStmt:
			if len(s.Lhs) == 1 && s.Lhs[0] == name {
				stmt, value = s, s.Rhs[0]
			}
		case *ast.DeclStmt:
			d, isGen := s.Decl.(*ast.GenDecl)
			if !isGen {
				break
			}

			for i, spec := range d.Specs {
				v, isValue := spec.(*ast.ValueSpec)
				if isValue && len(v.Names) == 1 && len(v.Values) == 1 && v.Names[0] == name {
					stmt, value, last = s, v.Values[0], i == len(d.Specs)-1
				}
			}
		}

		if stmt != nil {
			ok = true

			if last {
				next = following(stack[len(stack)-1], stmt)
			}
		}

		stack = append(stack, n)

		return true
	})

	return value, next, ok
}

// following returns the statement after stmt in parent, or parent when stmt is
// its init statement.
func following(parent ast.Node, stmt ast.Stmt) ast.Stmt {
	var list []ast.Stmt

	switch p := parent.(type) {
	case *ast.BlockStmt:
		list = p.List
	case *ast.CaseClause:
		list = p.Body
	case *ast.CommClause:
		list = p.Body
	case ast.Stmt:
		return p
	}

	i := slices.Index(list, stmt)
	if i < 0 || i+1 == len(list) {
		return nil
	}

	return list[i+1]
}

// effects tells what value, in fn, certainly does when it is evaluated: run a
// call, read what may change, make something new.
func (at *selected) effects(fn ast.Node, value ast.Expr) (calls, reads, creates bool) {
	variable := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && id.Obj != nil && id.Obj.Kind == ast.Var
	}
	// Of a package's variables only those of this file are known.
	packageLevel := func(id *ast.Ident) bool {
		_, spec := id.Obj.Decl.(*ast.ValueSpec)
		return spec && at.file.Scope.Lookup(id.Name) == id.Obj
	}
	// Once for all the names of value, which may be thousands.
	assigned := sync.OnceValue(func() map[token.Pos]bool { return assignedIn(fn) })

	ast.Inspect(value, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			switch fun := n.Fun.(type) {
			case *ast.Ident:
				switch {
				case fun.Obj == nil && (fun.Name == "make" || fun.Name == "new") && len(at.funcDecls(fun.Name, false)) == 0:
					creates = true
				case fun.Obj == nil:
					calls = calls || len(at.funcDecls(fun.Name, false)) > 0
				case fun.Obj.Kind == ast.Fun || fun.Obj.Kind == ast.Var:
					calls = true
				}
			case *ast.SelectorExpr:
				calls = calls || variable(fun.X)
			}
		case *ast.UnaryExpr:
			// The address of a variable stays the same.
			if _, name := ast.Unparen(n.X).(*ast.Ident); name && n.Op == token.AND {
				return false
			}

			calls = calls || n.Op == token.ARROW

			_, literal := ast.Unparen(n.X).(*ast.CompositeLit)
			creates = creates || n.Op == token.AND && literal
		case *ast.CompositeLit:
			switch t := n.Type.(type) {
			case *ast.MapType:
				creates = true
			case *ast.ArrayType:
				creates = creates || t.Len == nil
			}
		case *ast.IndexExpr:
			reads = reads || variable(n.X)
		case *ast.SliceExpr:
			reads = reads || variable(n.X)
		case *ast.TypeAssertExpr:
			reads = reads || variable(n.X)
		case *ast.StarExpr:
			reads = reads || variable(n.X)
		case *ast.Ident:
			if variable(n) {
				reads = reads || packageLevel(n) || assigned()[n.Obj.Pos()]
			}
		}

		return true
	})

	return calls, reads, creates
}

// changesBetween reports whether the planner would refuse to use one variable
// for value, written first and last within body: it calls or creates something,
// or a statement from first to last assigns what it reads.
func (at *selected) changesBetween(body ast.Node, value, first, last ast.Expr) bool {
	calls, _, creates := at.effects(body, value)
	ast.Inspect(value, func(n ast.Node) bool {
		_, literal := n.(*ast.FuncLit)
		creates = creates || literal

		return !creates
	})

	if calls || creates {
		return true
	}

	// The statements of the innermost list that holds both.
	var from, to token.Pos

	ast.Inspect(body, func(n ast.Node) bool {
		var list []ast.Stmt

		switch n := n.(type) {
		case *ast.BlockStmt:
			list = n.List
		case *ast.CaseClause:
			list = n.Body
		case *ast.CommClause:
			list = n.Body
		}

		holds := func(e ast.Expr) int {
			return slices.IndexFunc(list, func(s ast.Stmt) bool { return s.Pos() <= e.Pos() && e.End() <= s.End() })
		}

		i, j := holds(first), holds(last)
		if i >= 0 && j >= 0 {
			from, to = list[i].Pos(), list[j].End()
		}

		return true
	})

	assigned := map[token.Pos]bool{}

	ast.Inspect(body, func(n ast.Node) bool {
		if s, is := n.(ast.Stmt); is && from <= s.Pos() && s.End() <= to {
			maps.Copy(assigned, assignedIn(s))
			return false
		}

		return true
	})

	found := false

	ast.Inspect(value, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		found = found || ok && id.Obj != nil && assigned[id.Obj.Pos()]

		return !found
	})

	return found
}

// writtenTwice reports whether the package has another literal equal to lit.
func (at *selected) writtenTwice(lit *ast.BasicLit) bool {
	value := constant.MakeFromLiteral(lit.Value, lit.Kind, 0)
	found := false

	for _, f := range at.packageFiles() {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ImportSpec:
				return false
			case *ast.Field:
				// A tag is no value.
				ast.Inspect(n.Type, func(n ast.Node) bool {
					other, ok := n.(*ast.BasicLit)
					found = found || ok && other != lit && other.Kind == lit.Kind &&
						constant.Compare(value, token.EQL, constant.MakeFromLiteral(other.Value, other.Kind, 0))

					return !found
				})

				return false
			case *ast.BasicLit:
				found = found || n != lit && n.Kind == lit.Kind &&
					constant.Compare(value, token.EQL, constant.MakeFromLiteral(n.Value, n.Kind, 0))
			}

			return !found
		})
	}

	return found
}

// fixedSignature reports whether the parameters of fn cannot change: go test
// requires them, or the file uses it as a value.
func (at *selected) fixedSignature(fn *ast.FuncDecl) bool {
	if fn.Recv != nil {
		return false
	}

	if at.testEntry(fn) {
		return true
	}

	return slices.ContainsFunc(at.packageFiles(), func(f *ast.File) bool {
		return len(at.references(f, fn).values) > 0
	})
}

type references struct {
	calls  []*ast.CallExpr
	values []*ast.Ident // uses that are no calls
}

// references returns how file, of the package of fn, uses the function fn.
func (at *selected) references(file *ast.File, fn *ast.FuncDecl) references {
	var out references

	refers := func(id *ast.Ident) bool {
		if id.Name != fn.Name.Name || id == fn.Name {
			return false
		}

		if file == at.file {
			return id.Obj != nil && id.Obj == fn.Name.Obj
		}

		return slices.Contains(file.Unresolved, id)
	}
	skip := map[*ast.Ident]bool{}

	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			id, ok := ast.Unparen(n.Fun).(*ast.Ident)
			if ok && refers(id) {
				out.calls = append(out.calls, n)
				skip[id] = true
			}
		case *ast.KeyValueExpr:
			id, ok := n.Key.(*ast.Ident)
			if ok {
				skip[id] = true
			}
		case *ast.Ident:
			if !skip[n] && refers(n) {
				out.values = append(out.values, n)
			}
		}

		return true
	})

	return out
}

// keepsParameter reports whether the planner would refuse to remove the i-th
// parameter of fn, named name: the body uses it, and the calls in the package
// show that they do not all pass one constant.
func (at *selected) keepsParameter(fn *ast.FuncDecl, i int, name *ast.Ident) bool {
	if fn.Body == nil || name == nil || name.Name == "_" || name.Obj == nil {
		return false
	}

	method := fn.Recv != nil
	// Another method of the name may be what a call by it means.
	if method && (token.IsExported(fn.Name.Name) || len(at.funcDecls(fn.Name.Name, true)) > 1) {
		return false
	}

	uses := usesOf(fn.Body, name)
	handedOn := map[*ast.Ident]bool{}

	var calls []*ast.CallExpr

	for _, f := range at.packageFiles() {
		var of []*ast.CallExpr

		if method {
			of = methodCalls(f, fn.Name.Name)
		} else {
			of = at.references(f, fn).calls
		}

		calls = append(calls, of...)
	}

	var literals []string

	passed := 0

	for _, call := range calls {
		if i >= len(call.Args) {
			continue
		}

		switch arg := ast.Unparen(call.Args[i]).(type) {
		case *ast.BasicLit:
			// One constant may be written in several ways.
			literals = append(literals, constant.MakeFromLiteral(arg.Value, arg.Kind, 0).ExactString())
		case *ast.Ident:
			if arg.Obj == name.Obj && !uses.assigned {
				handedOn[arg] = true
				continue
			}

			if arg.Obj != nil && arg.Obj.Kind == ast.Var {
				passed = -len(calls) - 1
			}
		default:
			if !mayBeConstant(arg) {
				passed = -len(calls) - 1
			}
		}

		passed++
	}

	if !slices.ContainsFunc(uses.reads, func(id *ast.Ident) bool { return !handedOn[id] }) {
		return false
	}

	// Callers of an exported function may be in other packages.
	return passed < 0 || len(slices.Compact(slices.Sorted(slices.Values(literals)))) > 1 ||
		passed == 0 && !token.IsExported(fn.Name.Name)
}

func methodCalls(file *ast.File, name string) []*ast.CallExpr {
	var out []*ast.CallExpr

	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}

		sel, ok := call.Fun.(*ast.SelectorExpr)
		if ok && sel.Sel.Name == name {
			out = append(out, call)
		}

		return true
	})

	return out
}

// mayBeConstant is false for what no constant is written as.
func mayBeConstant(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.CompositeLit, *ast.FuncLit, *ast.IndexExpr, *ast.SliceExpr, *ast.TypeAssertExpr, *ast.StarExpr:
		return false
	case *ast.UnaryExpr:
		return e.Op != token.AND && e.Op != token.ARROW && mayBeConstant(e.X)
	case *ast.BinaryExpr:
		return mayBeConstant(e.X) && mayBeConstant(e.Y)
	case *ast.ParenExpr:
		return mayBeConstant(e.X)
	case *ast.Ident:
		return e.Obj == nil || e.Obj.Kind != ast.Var
	case *ast.CallExpr:
		// A conversion or a builtin of constants.
		return len(e.Args) == 1 && mayBeConstant(e.Args[0])
	}

	return true
}

// mayInline reports whether a declaration that call, in path, may mean as name
// can take the place of the call.
func (at *selected) mayInline(call *ast.CallExpr, name string, path []ast.Node) bool {
	_, method := call.Fun.(*ast.SelectorExpr)

	var decls []*ast.FuncDecl

	switch {
	case method:
		decls = at.methodDecls(name)
	case len(at.siblings) == 0:
		return true
	default:
		decls = at.funcDecls(name, false)
	}

	// Behind go and defer the body becomes a function literal.
	literal := slices.ContainsFunc(path, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.DeferStmt:
			return n.Call == call
		case *ast.GoStmt:
			return n.Call == call
		}

		return false
	})

	return slices.ContainsFunc(decls, func(fn *ast.FuncDecl) bool { return literal || !actsOnCaller(fn) })
}

// actsOnCaller reports whether the body of fn would return from, defer to, or
// recover in a caller it is written into.
func actsOnCaller(fn *ast.FuncDecl) bool {
	if fn.Body == nil {
		return false
	}

	value := false

	if len(fn.Body.List) == 1 {
		ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
		value = ok && len(ret.Results) == 1
	}

	acts := false

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			acts = acts || !value
		case *ast.DeferStmt, *ast.LabeledStmt:
			acts = true
		case *ast.CallExpr:
			id, ok := n.Fun.(*ast.Ident)
			acts = acts || ok && id.Name == "recover" && id.Obj == nil
		}

		return true
	})

	return acts
}
