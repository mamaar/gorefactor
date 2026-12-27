package navigation

import (
	"cmp"
	"context"
	"errors"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ast/astutil"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// Site is a place in a file, with its line and its column in bytes, both
// counted from 1. Of a dependency read from export data only the line is exact.
type Site struct {
	Location
	Line   int
	Column int
}

// CallNode is a function or method of a call hierarchy, or the package-level
// variables whose initializer calls.
type CallNode struct {
	Name     string // "init" for variables
	Receiver string // the name of a method's receiver type
	Package  string
	Variable bool
	At       Site // of the name
}

// Call is the other end of some calls, and where they are written.
type Call struct {
	Node  CallNode
	Sites []Site // in the caller, by path and offset
}

// FunctionAt returns the function or method named at offset of the file at
// path. It is ErrNoIdentifier when none is named there.
func (s *Snapshot) FunctionAt(ctx context.Context, path string, offset int) (*CallNode, error) {
	src, done, err := s.n.source(ctx, path)
	if err != nil {
		return nil, err
	}
	defer done()

	obj, err := src.functionAt(offset)
	if err != nil {
		return nil, err
	}

	node, err := s.n.calledNode(src.view, obj)
	if err != nil {
		return nil, err
	}

	return &node, nil
}

// IncomingCalls returns who calls the function named at offset of the file at
// path, or a method it stands for through an interface.
func (s *Snapshot) IncomingCalls(ctx context.Context, path string, offset int) ([]Call, error) {
	n := s.n

	builtin, err := n.inBuiltin(path)
	if err != nil || builtin {
		return nil, err // references to builtins are not searched
	}

	src, done, err := n.source(ctx, path)
	if err != nil {
		return nil, err
	}
	defer done()

	obj, err := src.functionAt(offset)
	if err != nil {
		return nil, err
	}

	fn, ok := obj.(*gotypes.Func)
	if !ok || fn.Pkg() == nil {
		return nil, nil // as above, for one named elsewhere
	}

	at, err := n.objectLocation(src.view, fn)
	if err != nil {
		return nil, err
	}

	views, home := n.views(src, path, at.Path)

	return callers(ctx, views, home, src.own(), fn, at, n.declares)
}

// OutgoingCalls returns what the function named at offset of the file at path
// calls, closures in it included. A call through an interface is one of its method.
func (s *Snapshot) OutgoingCalls(ctx context.Context, path string, offset int) ([]Call, error) {
	at, ok, err := s.bodyOf(ctx, path, offset)
	if !ok {
		return nil, err
	}

	// Where it is declared, which may be another file.
	src, done, err := s.n.source(ctx, at.Path)
	if err != nil {
		return nil, err
	}
	defer done()

	return src.callees(at.Offset, func(obj gotypes.Object) (CallNode, error) { return s.n.calledNode(src.view, obj) })
}

// bodyOf returns where the function named at offset is declared, unless the
// language declares it.
func (s *Snapshot) bodyOf(ctx context.Context, path string, offset int) (at Location, ok bool, err error) {
	builtin, err := s.n.inBuiltin(path)
	if err != nil || builtin {
		return Location{}, false, err
	}

	src, done, err := s.n.source(ctx, path)
	if err != nil {
		return Location{}, false, err
	}
	defer done()

	obj, err := src.functionAt(offset)
	if err != nil || isBuiltin(obj) {
		return Location{}, false, err
	}

	at, err = s.n.objectLocation(src.view, obj)

	return at, err == nil, err
}

// FunctionsNamed returns the functions that name, a function or Type.Method,
// declares in v's package of the directory dir, or in all of them without one. A
// bare name is that of functions and of methods. The packages of v must be
// type-checked.
func FunctionsNamed(v *analysis.View, dir, name string) []CallNode {
	receiver, method, dotted := strings.Cut(name, ".")
	if !dotted {
		method = name
	}

	var out []CallNode

	for path, pkg := range v.Workspace.Packages {
		if dir != "" && path != dir || pkg.TypesInfo == nil {
			continue
		}

		for id, obj := range pkg.TypesInfo.Defs {
			fn, ok := obj.(*gotypes.Func)
			if !ok || fn.Name() != method || !atPackageLevel(fn) {
				continue
			}

			node := funcNode(fn, siteOf(v.Workspace.FileSet, id.Pos(), len(id.Name)))
			if !dotted || node.Receiver == receiver {
				out = append(out, node)
			}
		}
	}

	return out
}

// atPackageLevel reports whether fn is a function, or a method of a type of its
// package's scope.
func atPackageLevel(fn *gotypes.Func) bool {
	recv := fn.Signature().Recv()
	if recv == nil {
		return true
	}

	t := recv.Type()

	ptr, ok := t.(*gotypes.Pointer)
	if ok {
		t = ptr.Elem()
	}

	named, ok := gotypes.Unalias(t).(*gotypes.Named)

	return ok && named.Obj().Parent() == fn.Pkg().Scope()
}

// Callers is IncomingCalls within v's workspace, for the function whose name is
// at the given place in it.
func Callers(ctx context.Context, v *analysis.View, at Location) ([]Call, error) {
	src := workspaceSource(v, at.Path)
	if src == nil {
		return nil, nil
	}

	obj, err := src.functionAt(at.Offset)
	if err != nil {
		return nil, nil //nolint:nilerr // a variable has no callers
	}

	fn, ok := obj.(*gotypes.Func)
	if !ok {
		return nil, nil
	}

	declares := func(pkgPath string) bool {
		_, ok := v.Workspace.ImportToPath[pkgPath]
		return ok
	}

	return callers(ctx, []*analysis.View{v}, 0, v, fn, at, declares)
}

// Callees is OutgoingCalls for the function whose name is at the given place in
// v's workspace. What is declared outside it calls nothing here. goroot is that
// of v's toolchain.
func Callees(v *analysis.View, at Location, goroot string) ([]Call, error) {
	src := workspaceSource(v, at.Path)
	if src == nil {
		return nil, nil
	}

	return src.callees(at.Offset, func(obj gotypes.Object) (CallNode, error) {
		fn, ok := obj.(*gotypes.Func)
		if !ok {
			return CallNode{}, ErrNoIdentifier // a function of package unsafe
		}

		site := siteOf(v.Workspace.FileSet, fn.Pos(), len(fn.Name()))
		// Export data's own spelling.
		site.Path = strings.Replace(site.Path, "$GOROOT", goroot, 1)

		return funcNode(fn, site), nil
	})
}

// functionAt returns the function, or function of package unsafe, at offset.
func (s *source) functionAt(offset int) (gotypes.Object, error) {
	obj, err := s.objectAt(offset)
	if err != nil {
		return nil, err
	}

	switch obj := obj.(type) {
	case *gotypes.Func:
		return obj.Origin(), nil
	case *gotypes.Builtin:
		return obj, nil
	}

	return nil, ErrNoIdentifier
}

func (n *Navigator) calledNode(v *analysis.View, obj gotypes.Object) (CallNode, error) {
	at, err := n.objectLocation(v, obj)
	if err != nil {
		return CallNode{}, err
	}

	site := Site{Location: at}

	fn, ok := obj.(*gotypes.Func)
	if ok {
		return funcNode(fn, site), nil
	}

	node := CallNode{Name: obj.Name(), At: site}
	if obj.Pkg() != nil {
		node.Package = obj.Pkg().Path()
	}

	return node, nil
}

func funcNode(fn *gotypes.Func, at Site) CallNode {
	node := CallNode{Name: fn.Name(), At: at}
	if fn.Pkg() != nil {
		node.Package = fn.Pkg().Path()
	}

	recv := fn.Signature().Recv()
	if recv == nil {
		return node
	}

	t := recv.Type()

	ptr, ok := t.(*gotypes.Pointer)
	if ok {
		t = ptr.Elem()
	}

	named, ok := gotypes.Unalias(t).(*gotypes.Named)
	if ok {
		node.Receiver = named.Obj().Name()
	}

	return node
}

// siteOf is the length bytes at pos.
func siteOf(fset *token.FileSet, pos token.Pos, length int) Site {
	p := fset.PositionFor(pos, false)

	return Site{Path: p.Filename, Offset: p.Offset, End: p.Offset + length, Line: p.Line, Column: p.Column}
}

func (s *source) site(node ast.Node) Site {
	return siteOf(s.fset, node.Pos(), int(node.End()-node.Pos()))
}

// callers groups the calls of fn, declared at at, by what they are in.
func callers(
	ctx context.Context, views []*analysis.View, home int, own *analysis.View, fn *gotypes.Func, at Location,
	declares func(string) bool,
) ([]Call, error) {
	d := analysis.Declaration{Name: fn.Name(), Path: at.Path, Offset: at.Offset, PkgPath: fn.Pkg().Path()}

	found, err := reach(ctx, views, home, own, fn, d, declares, callsIn)
	if err != nil {
		return nil, err
	}

	var calls callList

	for _, l := range found {
		for _, v := range views {
			src := workspaceSource(v, l.Path)
			if src == nil {
				continue
			}

			pos := src.fset.File(src.file.FileStart).Pos(l.Offset)

			node, ok := src.enclosing(pos)
			if ok {
				calls.add(node, siteOf(src.fset, pos, l.End-l.Offset))
			}

			break
		}
	}

	return calls.sorted(), nil
}

// callsIn returns where v's workspace calls what is declared at declarations.
func callsIn(ctx context.Context, v *analysis.View, declarations []analysis.Declaration) ([]Location, error) {
	idx, err := indexFor(ctx, v, declarations)
	if idx == nil {
		return nil, err
	}

	var out []Location

	for _, d := range declarations {
		for _, site := range idx.CallSitesAt(d) {
			f := v.Workspace.FileSet.File(site.Ident.Pos())
			out = append(out, Location{Path: site.File.Path, Offset: f.Offset(site.Ident.Pos()), End: f.Offset(site.Ident.End())})
		}
	}

	return out, nil
}

// enclosing returns the function declaration or package-level variables around
// pos, closures counting as part of it.
func (s *source) enclosing(pos token.Pos) (node CallNode, ok bool) {
	path, _ := astutil.PathEnclosingInterval(s.file, pos, pos)

	// From the inside out, so that the outermost one stays.
	for _, at := range path {
		switch at := at.(type) {
		case *ast.FuncDecl:
			node, ok = CallNode{Name: at.Name.Name, Package: s.pkg, At: s.site(at.Name)}, true

			if at.Recv != nil && len(at.Recv.List) > 0 {
				node.Receiver = baseTypeName(gotypes.ExprString(at.Recv.List[0].Type))
			}
		case *ast.ValueSpec:
			names := siteOf(s.fset, at.Names[0].Pos(), int(at.Names[len(at.Names)-1].End()-at.Names[0].Pos()))
			node, ok = CallNode{Name: "init", Package: s.pkg, Variable: true, At: names}, true
		}
	}

	return node, ok
}

// callees returns what the function declaration named at offset calls, each
// described by node, which is ErrNoIdentifier for what is left out.
func (s *source) callees(offset int, node func(gotypes.Object) (CallNode, error)) ([]Call, error) {
	pos := s.fset.File(s.file.FileStart).Pos(offset)

	var body *ast.FuncDecl

	for _, decl := range s.file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Name.Pos() == pos {
			body = fn
		}
	}

	if body == nil {
		return nil, nil // as for an interface method
	}

	var (
		calls  callList
		failed error
	)

	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || failed != nil {
			return failed == nil
		}

		obj := typeutil.Callee(s.info, call)

		switch obj := obj.(type) {
		case *gotypes.Func:
			// The method of error is nowhere declared to go to.
			if obj.Pkg() == nil {
				return true
			}
		case *gotypes.Builtin:
			if obj.Pkg() != gotypes.Unsafe {
				return true
			}
		default:
			return true // a conversion or the call of a function value
		}

		fn, ok := obj.(*gotypes.Func)
		if ok {
			obj = fn.Origin()
		}

		called, err := node(obj)
		if err != nil {
			if !errors.Is(err, ErrNoIdentifier) {
				failed = err
			}

			return true
		}

		calls.add(called, s.site(calleeName(call)))

		return true
	})

	return calls.sorted(), failed
}

// calleeName is the identifier that names what call calls.
func calleeName(call *ast.CallExpr) ast.Expr {
	fun := ast.Unparen(call.Fun)

	switch f := fun.(type) {
	case *ast.IndexExpr:
		fun = f.X
	case *ast.IndexListExpr:
		fun = f.X
	}

	sel, ok := fun.(*ast.SelectorExpr)
	if ok {
		return sel.Sel
	}

	return fun
}

// callList gathers calls by the node at the other end.
type callList struct {
	calls []Call
	index map[callKey]int
}

// callKey tells nodes apart, also two that export data puts in one place.
type callKey struct {
	at             Location
	receiver, name string
}

func (l *callList) add(node CallNode, site Site) {
	key := callKey{node.At.Location, node.Receiver, node.Name}

	i, ok := l.index[key]
	if !ok {
		if l.index == nil {
			l.index = make(map[callKey]int)
		}

		i = len(l.calls)
		l.index[key] = i
		l.calls = append(l.calls, Call{Node: node})
	}

	l.calls[i].Sites = append(l.calls[i].Sites, site)
}

func compareSites(a, b Site) int {
	return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Offset, b.Offset))
}

func (l *callList) sorted() []Call {
	for i := range l.calls {
		slices.SortFunc(l.calls[i].Sites, compareSites)
	}

	slices.SortFunc(l.calls, func(a, b Call) int { return compareSites(a.Node.At, b.Node.At) })

	return l.calls
}
