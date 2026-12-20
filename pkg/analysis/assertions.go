package analysis

import (
	"go/ast"
	"go/token"
	gotypes "go/types"
	"maps"
	"slices"

	"golang.org/x/tools/go/types/typeutil"

	"github.com/mamaar/gorefactor/pkg/types"
)

// InterfaceAssertions returns, by the position of an interface method's name, a
// type assertion or type switch case outside the deleted nodes that names an
// interface with the method, in tests too. Dropping the method from the
// interface changes which values such a site matches. So does a pointer to the
// interface converted to an empty interface (errors.As, reflection), and the
// interface as a type argument of a generic function or type that asserts to the
// type parameter, errors.AsType and reflect.TypeFor included.
func InterfaceAssertions(ws *types.Workspace, deleted map[ast.Node]bool) map[token.Pos]ImplicitUse {
	uses := make(map[token.Pos]ImplicitUse)

	for _, s := range assertionSites(ws, deleted, packageFiles) {
		recordMethods(uses, s.typ, s.pos, s.file, s.what)
	}

	return uses
}

// assertionSite is a place whose meaning depends on which values implement the
// interface typ.
type assertionSite struct {
	typ  gotypes.Type
	pos  token.Pos
	file *types.File
	what string
}

// assertedInterfaces returns the interfaces the non-test code of ws outside the
// deleted nodes asserts to, in the ways InterfaceAssertions knows, each once.
func assertedInterfaces(ws *types.Workspace, deleted map[ast.Node]bool) []*gotypes.Interface {
	var (
		out  []*gotypes.Interface
		seen typeutil.Map
	)

	for _, s := range assertionSites(ws, deleted, func(pkg *types.Package) []*types.File { return sortedFiles(pkg.Files) }) {
		iface, ok := underlying(s.typ).(*gotypes.Interface)
		if !ok || isTypeParam(s.typ) || seen.At(iface) != nil {
			continue
		}

		seen.Set(iface, true)
		out = append(out, iface)
	}

	return out
}

// assertionSites returns the sites in the files that files selects, outside the
// deleted nodes.
func assertionSites(ws *types.Workspace, deleted map[ast.Node]bool, files func(*types.Package) []*types.File) []assertionSite {
	var sites []assertionSite

	asserting := assertingGenerics(ws, deleted)

	eachTypedFile(ws, files, func(file *types.File, info *gotypes.Info) {
		if file.AST == nil {
			return
		}

		add := func(typ ast.Expr, what string) {
			sites = append(sites, assertionSite{info.TypeOf(typ), typ.Pos(), file, what})
		}

		ast.Inspect(file.AST, func(n ast.Node) bool {
			if deleted[n] {
				return false
			}

			switch n := n.(type) {
			case *ast.Ident:
				instantiation(n, info, asserting, func(arg gotypes.Type, callee gotypes.Object) {
					sites = append(sites, assertionSite{arg, n.Pos(), file, "the interface is a type argument of " + callee.Name() + ", which asserts to it"})
				})
			case *ast.TypeAssertExpr:
				if n.Type != nil {
					add(n.Type, "a type assertion names an interface with the method")
				}
			case *ast.TypeSwitchStmt:
				for _, clause := range n.Body.List {
					for _, e := range clause.(*ast.CaseClause).List {
						add(e, "a type switch case names an interface with the method")
					}
				}
			}

			return true
		})
	})

	for _, c := range conversionsIn(ws, deleted, files) {
		elem, ok := pointerToInterface(c)
		if ok && !isTypeParam(elem) {
			sites = append(sites, assertionSite{elem, c.at, c.file, "a pointer to an interface with the method is converted to an empty interface here, where errors.As or reflection may assert to it"})
		}
	}

	return sites
}

// pointerToInterface returns the interface or type parameter that c's value
// points to when c converts such a pointer to an empty interface.
func pointerToInterface(c conversion) (gotypes.Type, bool) {
	ptr, ok := underlying(c.src).(*gotypes.Pointer)
	if !ok || !gotypes.IsInterface(ptr.Elem()) || c.dst.Underlying().(*gotypes.Interface).NumMethods() != 0 {
		return nil, false
	}

	return ptr.Elem(), true
}

func isTypeParam(t gotypes.Type) bool {
	_, ok := gotypes.Unalias(t).(*gotypes.TypeParam)
	return ok
}

func packageFiles(pkg *types.Package) []*types.File {
	return slices.Concat(sortedFiles(pkg.Files), sortedFiles(pkg.TestFiles))
}

// recordMethods records, for each method of t if it is an interface, a use at
// pos that matches more values without the method.
func recordMethods(uses map[token.Pos]ImplicitUse, t gotypes.Type, pos token.Pos, file *types.File, what string) {
	iface, ok := underlying(t).(*gotypes.Interface)
	if !ok || isTypeParam(t) {
		return
	}

	for m := range iface.Methods() {
		_, seen := uses[m.Origin().Pos()]
		if !seen {
			uses[m.Origin().Pos()] = ImplicitUse{Pos: pos, File: file, Reason: what + ", and would match more values without the method"}
		}
	}
}

// eachTypedFile calls visit for every file that files selects of the
// type-checked packages of ws, with the type information of the package clause
// it belongs to.
func eachTypedFile(ws *types.Workspace, files func(*types.Package) []*types.File, visit func(*types.File, *gotypes.Info)) {
	for _, key := range slices.Sorted(maps.Keys(ws.Packages)) {
		pkg := ws.Packages[key]
		if pkg.TypesInfo == nil {
			continue
		}

		for _, file := range files(pkg) {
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

// instantiation calls found with each type argument of the generic function or
// type that the identifier id instantiates and that asserts to it.
func instantiation(id *ast.Ident, info *gotypes.Info, asserting map[gotypes.Object][]bool, found func(arg gotypes.Type, callee gotypes.Object)) {
	inst, ok := info.Instances[id]
	if !ok {
		return
	}

	callee := info.Uses[id]

	fn, ok := callee.(*gotypes.Func)
	if ok {
		callee = fn.Origin()
	}

	asserted := assertedParams(callee, asserting)
	for i := range inst.TypeArgs.Len() {
		if i < len(asserted) && asserted[i] {
			found(inst.TypeArgs.At(i), callee)
		}
	}
}

// assertedParams returns, per type parameter of the generic function or type
// obj, whether it asserts to it.
func assertedParams(obj gotypes.Object, asserting map[gotypes.Object][]bool) []bool {
	if obj != nil && obj.Pkg() != nil && (obj.Pkg().Path() == "errors" && obj.Name() == "AsType" || obj.Pkg().Path() == "reflect" && obj.Name() == "TypeFor") {
		return []bool{true}
	}

	return asserting[obj]
}

// assertingGenerics returns the generic functions and types of ws outside the
// deleted nodes that assert or type-switch to one of their type parameters,
// directly, through a pointer to it given to errors.As or reflection, or by
// passing it on to another such function or type, with which parameters. The
// passing on can be anywhere in a declaration: a body, a signature, a field, an
// embedded type. A type asserts to a parameter when any of its methods does.
func assertingGenerics(ws *types.Workspace, deleted map[ast.Node]bool) map[gotypes.Object][]bool {
	type generic struct {
		key     gotypes.Object // the function, or the name of the type
		tparams *gotypes.TypeParamList
		decl    ast.Node   // the declaration or type spec
		parts   []ast.Node // what to look in for uses of the parameters
		file    *types.File
		info    *gotypes.Info
	}

	var generics []generic

	asserting := make(map[gotypes.Object][]bool)

	add := func(g generic) {
		if g.key == nil || g.tparams.Len() == 0 {
			return
		}

		generics = append(generics, g)

		if asserting[g.key] == nil {
			asserting[g.key] = make([]bool, g.tparams.Len())
		}
	}

	eachTypedFile(ws, packageFiles, func(file *types.File, info *gotypes.Info) {
		if file.AST == nil {
			return
		}

		for _, d := range file.AST.Decls {
			switch decl := d.(type) {
			case *ast.FuncDecl:
				fn, ok := info.Defs[decl.Name].(*gotypes.Func)
				if !ok || deleted[decl] {
					continue
				}

				sig := fn.Signature()
				g := generic{gotypes.Object(fn), sig.TypeParams(), decl, []ast.Node{decl.Type, decl.Body}, file, info}

				if sig.Recv() != nil {
					g.key, g.tparams = genericTypeName(sig.Recv().Type()), sig.RecvTypeParams()
				}

				if decl.Body != nil {
					add(g)
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok || ts.TypeParams == nil || deleted[ts] {
						continue
					}

					tn, ok := info.Defs[ts.Name].(*gotypes.TypeName)
					if !ok {
						continue
					}

					tparams := typeParamsOf(tn.Type())
					add(generic{tn, tparams, ts, []ast.Node{ts.Type}, file, info})
				}
			}
		}
	})

	changed := true
	mark := func(g generic, t gotypes.Type) {
		tp, ok := gotypes.Unalias(t).(*gotypes.TypeParam)
		if ok && tp.Index() < g.tparams.Len() && g.tparams.At(tp.Index()) == tp && !asserting[g.key][tp.Index()] {
			asserting[g.key][tp.Index()] = true
			changed = true
		}
	}

	for _, c := range conversionsIn(ws, deleted, packageFiles) {
		elem, ok := pointerToInterface(c)
		if !ok {
			continue
		}

		for _, g := range generics {
			if g.file == c.file && g.decl.Pos() <= c.at && c.at < g.decl.End() {
				mark(g, elem)
			}
		}
	}

	for changed {
		changed = false

		for _, g := range generics {
			for _, part := range g.parts {
				ast.Inspect(part, func(n ast.Node) bool {
					if n == nil || deleted[n] {
						return false
					}

					switch n := n.(type) {
					case *ast.TypeAssertExpr:
						if n.Type != nil {
							mark(g, g.info.TypeOf(n.Type))
						}
					case *ast.TypeSwitchStmt:
						for _, clause := range n.Body.List {
							for _, e := range clause.(*ast.CaseClause).List {
								mark(g, g.info.TypeOf(e))
							}
						}
					case *ast.Ident:
						instantiation(n, g.info, asserting, func(arg gotypes.Type, _ gotypes.Object) { mark(g, arg) })
					}

					return true
				})
			}
		}
	}

	return asserting
}

// typeParamsOf returns the type parameters of the generic named or alias type t.
func typeParamsOf(t gotypes.Type) *gotypes.TypeParamList {
	switch t := t.(type) {
	case *gotypes.Named:
		return t.TypeParams()
	case *gotypes.Alias:
		return t.TypeParams()
	}

	return nil
}

// genericTypeName returns the name of the generic type a method's receiver
// type t is of.
func genericTypeName(t gotypes.Type) gotypes.Object {
	ptr, ok := t.(*gotypes.Pointer)
	if ok {
		t = ptr.Elem()
	}

	named, ok := gotypes.Unalias(t).(*gotypes.Named)
	if !ok {
		return nil
	}

	return named.Origin().Obj()
}
