package lsp

// The refactorings of a declared name and all that use it.

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/navigation"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

// declaredName returns the declaration of the file whose name has the
// selection: a function, or a type or value outside any function.
func (at *selected) declaredName() (name *ast.Ident, decl ast.Decl, ok bool) {
	// What the package declares is right below the file.
	path := at.enclosing()
	if len(path) < 2 {
		return nil, nil, false
	}

	var names []*ast.Ident

	switch d := path[1].(type) {
	case *ast.FuncDecl:
		decl, names = d, []*ast.Ident{d.Name}
	case *ast.GenDecl:
		if len(path) < 3 {
			return nil, nil, false
		}

		switch spec := path[2].(type) {
		case *ast.TypeSpec:
			decl, names = d, []*ast.Ident{spec.Name}
		case *ast.ValueSpec:
			decl, names = d, spec.Names
		}
	}

	i := slices.IndexFunc(names, func(n *ast.Ident) bool { return n.Name != "_" && at.holds(n) })
	if i < 0 {
		return nil, nil, false
	}

	return names[i], decl, true
}

// runByGo reports whether fn is main, init or one that go test calls.
func (at *selected) runByGo(fn *ast.FuncDecl) bool {
	if fn.Recv != nil {
		return false
	}

	return fn.Name.Name == "init" || fn.Name.Name == "main" && at.file.Name.Name == "main" || at.testEntry(fn)
}

// testEntry reports whether go test calls fn.
func (at *selected) testEntry(fn *ast.FuncDecl) bool {
	if fn.Recv != nil || !strings.HasSuffix(at.path, "_test.go") || !analysis.IsTestEntryPointName(fn.Name.Name) {
		return false
	}

	params := fn.Type.Params.List
	if len(params) == 0 {
		return strings.HasPrefix(fn.Name.Name, "Example")
	}

	return len(params) == 1 && strings.HasPrefix(gotypes.ExprString(params[0].Type), "*testing.")
}

// declaredTarget is the function, type or value that name declares in the
// file of the selection, for the planners to load the modules that use it.
func (at *selected) declaredTarget(name *ast.Ident, decl ast.Decl) *navigation.Target {
	target := &navigation.Target{
		Kind: navigation.PackageSymbol, Name: name.Name, Declared: navigation.Location{Path: at.path},
	}

	if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv != nil {
		target.Kind, target.Type = navigation.MethodName, receiverName(fn)
	}

	return target
}

func safeDelete(at *selected) *refactoring {
	name, decl, ok := at.declaredName()
	if !ok || refactor.IsGeneratedSource(at.path, at.content) || at.usedInPackage(name, decl) {
		return nil
	}

	symbol := name.Name

	switch d := decl.(type) {
	case *ast.FuncDecl:
		if at.runByGo(d) || d.Recv != nil && receiverName(d) == "" {
			return nil
		}

		if d.Recv != nil {
			symbol = receiverName(d) + "." + symbol
		}
	case *ast.GenDecl:
		if refactor.CheckSpecRemoval(d, func(id *ast.Ident) bool { return id == name }) != nil {
			return nil
		}
	}

	return &refactoring{title: "Safe delete " + symbol, signature: at.declaredTarget(name, decl), prepare: planned(
		func(engine *refactor.DefaultEngine, _ *types.Workspace) (*types.RefactoringPlan, error) {
			plan, blockers, err := engine.SafeDeleteWithBlockers(types.SafeDeleteRequest{Symbol: symbol, SourceFile: at.path})
			if err != nil && len(blockers) > 0 {
				// A use that a reference names says most.
				use := blockers[max(0, slices.IndexFunc(blockers, func(b types.Blocker) bool { return b.Implicit == "" }))]

				return nil, fmt.Errorf("cannot delete %s: it is used at %s:%d%s", symbol, use.File, use.Line, use.Note())
			}

			return plan, err
		})}
}

// usedInPackage reports whether a file of the package certainly uses what name
// declares in decl, outside what a safe delete takes with it.
func (at *selected) usedInPackage(name *ast.Ident, decl ast.Decl) bool {
	fn, isFunc := decl.(*ast.FuncDecl)
	if isFunc && fn.Recv != nil {
		return at.usedByItsType(fn)
	}

	for _, file := range at.packageFiles() {
		refers := func(id *ast.Ident) bool {
			if id == name || id.Name != name.Name {
				return false
			}

			if file == at.file {
				return name.Obj != nil && id.Obj == name.Obj
			}

			return slices.Contains(file.Unresolved, id)
		}
		used := false

		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				// The methods of a type go with it.
				return n.Name != name && receiverName(n) != name.Name
			case *ast.TypeSpec:
				return n.Name != name
			case *ast.ValueSpec:
				return !slices.Contains(n.Names, name)
			case *ast.KeyValueExpr:
				// A key may name a field.
				ast.Inspect(n.Value, func(v ast.Node) bool {
					id, ok := v.(*ast.Ident)
					used = used || ok && refers(id)

					return true
				})

				return false
			case *ast.Ident:
				used = used || refers(n)
			}

			return true
		})

		if used {
			return true
		}
	}

	return false
}

// usedByItsType reports whether another method of the type of method selects
// it on its receiver. Other selectors of the name may mean something else.
func (at *selected) usedByItsType(method *ast.FuncDecl) bool {
	of := receiverName(method)

	for _, file := range at.packageFiles() {
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn == method || receiverName(fn) != of || len(fn.Recv.List[0].Names) == 0 || fn.Body == nil {
				continue
			}

			receiver := fn.Recv.List[0].Names[0].Obj
			used := false

			ast.Inspect(fn.Body, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if ok && sel.Sel.Name == method.Name.Name {
					x, isName := sel.X.(*ast.Ident)
					used = used || isName && receiver != nil && x.Obj == receiver
				}

				return true
			})

			if used {
				return true
			}
		}
	}

	return false
}

func inlineAllCalls(at *selected) *refactoring {
	if name, decl, ok := at.declaredName(); ok {
		fn, isFunc := decl.(*ast.FuncDecl)
		if !isFunc || at.runByGo(fn) || !at.mayInlineEveryCall(fn) {
			return nil
		}

		r := allCalls(name.Name, fn.Recv != nil)
		r.signature = at.declaredTarget(name, decl)
		r.prepare = planned(inlineEveryCall(at.path, r.signature))

		return r
	}

	call, ok := at.inlinableCall()
	if !ok {
		return nil
	}

	_, method := call.call.Fun.(*ast.SelectorExpr)
	r := allCalls(call.name.Name, method)
	offset := at.offset(call.name.Pos())
	r.prepare = func(ctx context.Context, snap *navigation.Snapshot) (planner, error) {
		target, err := at.calledTarget(ctx, snap, call.name.Name, offset)
		if err != nil {
			return nil, err
		}

		// Read once prepare returns, to load the modules that use the target.
		r.signature = target

		return inlineEveryCall(at.path, target), nil
	}

	return r
}

// allCalls is the action on the calls of name, without its plan.
func allCalls(name string, method bool) *refactoring {
	title := "Inline all calls of " + name
	if !method {
		// A function is inlined where its package calls it.
		title += " in its package"
	}

	return &refactoring{title: title + ", keeping the declaration"}
}

func inlineEveryCall(path string, target *navigation.Target) planner {
	return func(engine *refactor.DefaultEngine, _ *types.Workspace) (*types.RefactoringPlan, error) {
		if target.Kind == navigation.MethodName {
			return engine.InlineMethodAcrossConfigs(types.InlineMethodRequest{
				MethodName: target.Name, SourceStruct: target.Type,
			})
		}

		if filepath.Dir(path) != target.Dir() {
			return nil, errors.New("only a function of the same package can be inlined")
		}

		return engine.InlineFunctionAcrossConfigs(types.InlineFunctionRequest{
			FunctionName: target.Name, SourceFile: target.Declared.Path,
		})
	}
}

// mayInlineEveryCall reports whether some call of fn may be there to inline,
// and none that the syntax shows would have the body act on its caller.
func (at *selected) mayInlineEveryCall(fn *ast.FuncDecl) bool {
	if fn.Body == nil {
		return false
	}

	method := fn.Recv != nil
	calls, plain := 0, false

	for _, file := range at.packageFiles() {
		var of []*ast.CallExpr

		if method {
			of = methodCalls(file, fn.Name.Name)
		} else {
			of = at.references(file, fn).calls
		}

		// Behind go and defer the body becomes a function literal.
		literal := map[*ast.CallExpr]bool{}

		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.DeferStmt:
				literal[n.Call] = true
			case *ast.GoStmt:
				literal[n.Call] = true
			}

			return true
		})

		calls += len(of)
		plain = plain || slices.ContainsFunc(of, func(c *ast.CallExpr) bool { return !literal[c] })
	}

	if actsOnCaller(fn) {
		return calls > 0 && !plain
	}

	// An exported method may be called from other packages.
	return calls > 0 || method && token.IsExported(fn.Name.Name)
}

func addContext(at *selected) *refactoring {
	name, decl, ok := at.declaredName()
	if !ok {
		return nil
	}

	fn, ok := decl.(*ast.FuncDecl)
	// A test or a function used as a value keeps its signature.
	if !ok || at.runByGo(fn) || at.fixedSignature(fn) || at.takesContext(fn) ||
		fn.Recv != nil && receiverName(fn) == "" || refactor.IsGeneratedSource(at.path, at.content) {
		return nil
	}

	symbol := name.Name
	if fn.Recv != nil {
		symbol = receiverName(fn) + "." + symbol
	}

	return &refactoring{
		title:     "Add context.Context to " + symbol + " and its callers",
		signature: at.declaredTarget(name, decl),
		prepare: planned(func(engine *refactor.DefaultEngine, _ *types.Workspace) (*types.RefactoringPlan, error) {
			return engine.ThreadContextAcrossConfigs(types.ThreadContextRequest{
				FunctionName: symbol, SourceFile: at.path,
			})
		}),
	}
}

// takesContext reports whether a parameter of fn is written as context.Context.
func (at *selected) takesContext(fn *ast.FuncDecl) bool {
	written := "context.Context"

	for _, spec := range at.file.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil || p != "context" || spec.Name == nil {
			continue
		}

		written = spec.Name.Name + ".Context"
		if spec.Name.Name == "." {
			written = "Context"
		}
	}

	return slices.ContainsFunc(fn.Type.Params.List, func(f *ast.Field) bool { return gotypes.ExprString(f.Type) == written })
}
