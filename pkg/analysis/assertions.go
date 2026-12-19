package analysis

import (
	"go/ast"
	"go/token"
	gotypes "go/types"
	"maps"
	"slices"

	"github.com/mamaar/gorefactor/pkg/types"
)

// InterfaceAssertions returns, by the position of an interface method's name, a
// type assertion or type switch case outside the deleted nodes that names an
// interface with the method, in tests too. Dropping the method from the
// interface changes which values such a site matches. So does a pointer to the
// interface converted to an empty interface (errors.As, reflection), and the
// interface as a type argument of a generic function that asserts to the type
// parameter, errors.AsType and reflect.TypeFor included.
func InterfaceAssertions(ws *types.Workspace, deleted map[ast.Node]bool) map[token.Pos]ImplicitUse {
	uses := make(map[token.Pos]ImplicitUse)
	asserting := assertingFunctions(ws, deleted)

	eachTypedFile(ws, func(file *types.File, info *gotypes.Info) {
		assertionsIn(file, info, deleted, asserting, uses)
	})

	for _, c := range conversionsIn(ws, deleted, packageFiles) {
		ptr, ok := underlying(c.src).(*gotypes.Pointer)
		if !ok || !gotypes.IsInterface(ptr.Elem()) || c.dst.Underlying().(*gotypes.Interface).NumMethods() != 0 {
			continue
		}

		recordMethods(uses, ptr.Elem(), c.at, c.file, "a pointer to an interface with the method is converted to an empty interface here, where errors.As or reflection may assert to it")
	}

	return uses
}

func packageFiles(pkg *types.Package) []*types.File {
	return slices.Concat(sortedFiles(pkg.Files), sortedFiles(pkg.TestFiles))
}

// recordMethods records, for each method of t if it is an interface, a use at
// pos that matches more values without the method.
func recordMethods(uses map[token.Pos]ImplicitUse, t gotypes.Type, pos token.Pos, file *types.File, what string) {
	iface, ok := underlying(t).(*gotypes.Interface)
	if !ok {
		return
	}

	for m := range iface.Methods() {
		_, seen := uses[m.Origin().Pos()]
		if !seen {
			uses[m.Origin().Pos()] = ImplicitUse{Pos: pos, File: file, Reason: what + ", and would match more values without the method"}
		}
	}
}

// eachTypedFile calls visit for every file of the type-checked packages of ws,
// tests included, with the type information of the package clause it belongs to.
func eachTypedFile(ws *types.Workspace, visit func(*types.File, *gotypes.Info)) {
	for _, key := range slices.Sorted(maps.Keys(ws.Packages)) {
		pkg := ws.Packages[key]
		if pkg.TypesInfo == nil {
			continue
		}

		for _, file := range slices.Concat(sortedFiles(pkg.Files), sortedFiles(pkg.TestFiles)) {
			info := pkg.TypesInfo
			if pkg.ExternalTestTypesInfo != nil && file.AST != nil && file.AST.Name.Name != pkg.Name {
				info = pkg.ExternalTestTypesInfo
			}

			visit(file, info)
		}
	}
}

func sortedFiles(files map[string]*types.File) []*types.File {
	return slices.Collect(func(yield func(*types.File) bool) {
		for _, name := range slices.Sorted(maps.Keys(files)) {
			if !yield(files[name]) {
				return
			}
		}
	})
}

func assertionsIn(file *types.File, info *gotypes.Info, deleted map[ast.Node]bool, asserting map[*gotypes.Func][]bool, uses map[token.Pos]ImplicitUse) {
	if file.AST == nil {
		return
	}

	record := func(typ ast.Expr, what string) {
		recordMethods(uses, info.TypeOf(typ), typ.Pos(), file, what+" names an interface with the method")
	}

	ast.Inspect(file.AST, func(n ast.Node) bool {
		if deleted[n] {
			return false
		}

		switch n := n.(type) {
		case *ast.Ident:
			instantiation(n, info, asserting, func(arg gotypes.Type, callee *gotypes.Func) {
				recordMethods(uses, arg, n.Pos(), file, "the interface is a type argument of "+callee.Name()+", which asserts to it")
			})
		case *ast.TypeAssertExpr:
			if n.Type != nil {
				record(n.Type, "a type assertion")
			}
		case *ast.TypeSwitchStmt:
			for _, clause := range n.Body.List {
				for _, e := range clause.(*ast.CaseClause).List {
					record(e, "a type switch case")
				}
			}
		}

		return true
	})
}

// instantiation calls found with each type argument of the generic function
// that the identifier id instantiates and that function asserts to.
func instantiation(id *ast.Ident, info *gotypes.Info, asserting map[*gotypes.Func][]bool, found func(arg gotypes.Type, callee *gotypes.Func)) {
	inst, ok := info.Instances[id]
	if !ok {
		return
	}

	callee, ok := info.Uses[id].(*gotypes.Func)
	if !ok {
		return
	}

	asserted := assertedParams(callee.Origin(), asserting)
	for i := range inst.TypeArgs.Len() {
		if i < len(asserted) && asserted[i] {
			found(inst.TypeArgs.At(i), callee)
		}
	}
}

// assertedParams returns, per type parameter of fn, whether fn asserts to it.
func assertedParams(fn *gotypes.Func, asserting map[*gotypes.Func][]bool) []bool {
	if fn.Pkg() != nil && (fn.Pkg().Path() == "errors" && fn.Name() == "AsType" || fn.Pkg().Path() == "reflect" && fn.Name() == "TypeFor") {
		return []bool{true}
	}

	return asserting[fn]
}

// assertingFunctions returns the generic functions of ws outside the deleted
// nodes that assert or type-switch to one of their type parameters, directly
// or by passing it on to another such function, with which parameters.
func assertingFunctions(ws *types.Workspace, deleted map[ast.Node]bool) map[*gotypes.Func][]bool {
	type generic struct {
		fn   *gotypes.Func
		decl *ast.FuncDecl
		info *gotypes.Info
	}

	var generics []generic

	asserting := make(map[*gotypes.Func][]bool)

	eachTypedFile(ws, func(file *types.File, info *gotypes.Info) {
		if file.AST == nil {
			return
		}

		for _, d := range file.AST.Decls {
			decl, ok := d.(*ast.FuncDecl)
			if !ok || decl.Body == nil || decl.Type.TypeParams == nil || deleted[decl] {
				continue
			}

			fn, ok := info.Defs[decl.Name].(*gotypes.Func)
			if ok {
				generics = append(generics, generic{fn, decl, info})
				asserting[fn] = make([]bool, fn.Type().(*gotypes.Signature).TypeParams().Len())
			}
		}
	})

	for changed := true; changed; {
		changed = false

		for _, g := range generics {
			tparams := g.fn.Type().(*gotypes.Signature).TypeParams()

			mark := func(t gotypes.Type) {
				tp, ok := gotypes.Unalias(t).(*gotypes.TypeParam)
				if ok && tp.Index() < tparams.Len() && tparams.At(tp.Index()) == tp && !asserting[g.fn][tp.Index()] {
					asserting[g.fn][tp.Index()] = true
					changed = true
				}
			}

			ast.Inspect(g.decl.Body, func(n ast.Node) bool {
				if deleted[n] {
					return false
				}

				switch n := n.(type) {
				case *ast.TypeAssertExpr:
					if n.Type != nil {
						mark(g.info.TypeOf(n.Type))
					}
				case *ast.CaseClause:
					for _, e := range n.List {
						mark(g.info.TypeOf(e))
					}
				case *ast.Ident:
					instantiation(n, g.info, asserting, func(arg gotypes.Type, _ *gotypes.Func) { mark(arg) })
				}

				return true
			})
		}
	}

	return asserting
}
