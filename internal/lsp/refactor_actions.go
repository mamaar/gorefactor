package lsp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/navigation"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

const (
	refactorExtract = "refactor.extract"
	refactorInline  = "refactor.inline"
	refactorRewrite = "refactor.rewrite"
)

// refactorings are the refactorings offered as code actions, in that order.
var refactorings = []refactorAction{
	// What repairs an error comes first.
	{quickFix + ".stubMethods", stubMethods},
	{quickFix + ".declare", declareName},
	{refactorExtract + ".function", extractFunction},
	{refactorExtract + ".method", extractMethod},
	{refactorExtract + ".variable", extractVariable},
	{refactorExtract + ".variableAll", extractVariableAll},
	{refactorExtract + ".constant", extractConstant},
	{refactorExtract + ".constantOne", extractOneConstant},
	{refactorExtract + ".interface", extractInterface},
	{refactorExtract + ".toNewFile", extractToNewFile},
	{refactorInline + ".variable", inlineVariable},
	{refactorInline + ".call", inlineCall},
	{refactorInline + ".callAll", inlineAllCalls},
	{refactorRewrite + ".eliminateDotImport", eliminateDotImport},
	{refactorRewrite + ".safeDelete", safeDelete},
	{refactorRewrite + ".addContext", addContext},
	{refactorRewrite + ".removeParam", removeParam},
	{refactorRewrite + ".moveParamLeft", moveParam(-1, "left")},
	{refactorRewrite + ".moveParamRight", moveParam(1, "right")},
	{refactorRewrite + ".groupParams", groupParams},
	{refactorRewrite + ".fillStruct", fillStruct},
	{refactorRewrite + ".fillSwitch", fillSwitch},
	{refactorRewrite + ".addTags", structTags(true, "Add json tags")},
	{refactorRewrite + ".removeTags", structTags(false, "Remove struct tags")},
	{refactorRewrite + ".invertIf", invertIf},
	{refactorRewrite + ".splitLines", rewriter("Split lines", refactor.SplitLinesChanges)},
	{refactorRewrite + ".joinLines", rewriter("Join lines", refactor.JoinLinesChanges)},
	{refactorRewrite + ".changeQuote", rewriter("Change string quotes", refactor.ChangeQuoteChanges)},
	{moveSymbolKind, moveSymbol},
	{implementInterfaceKind, implementInterface},
	{sourceAddTest, addTest},
}

// selected is the selection of a request in the syntax of its file.
type selected struct {
	path    string
	content []byte
	fset    *token.FileSet
	file    *ast.File
	// from and to are the selection without the space around it, equal for a cursor.
	from, to int
	// siblings are the files in the folder of the file, and methodDecls the
	// methods of a name that the workspace declares.
	siblings []*analysis.SourceFile
	// defaultBuild says the default build, where moves are planned, has the file.
	defaultBuild bool
	methodDecls  func(name string) []*ast.FuncDecl
	// errors returns the compile errors that reach into the selection.
	errors func() []navigation.Diagnostic
	// canFill reports whether the literal or switch with the brace at an offset
	// lacks something.
	canFill func(offset int) bool
	// canDeclare reports whether the member selected at an offset can be declared.
	canDeclare func(offset int) bool
	// createsFiles says that the client creates a file when an edit asks it to,
	// and prompts that it asks what a command needs.
	createsFiles, prompts bool
}

// selection parses the file at path; ok is false when it does not parse, which
// the planners need it to.
func (s *server) selection(
	ctx context.Context, snap *navigation.Snapshot, path string, content []byte, within span,
) (at *selected, ok bool, err error) {
	from, err := s.encoding.offset(content, within.Start)
	if err != nil {
		return nil, false, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	to, err := s.encoding.offset(content, within.End)
	if err != nil {
		return nil, false, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	first, last := from, to

	for from < to && strings.IndexByte(" \t\r\n", content[from]) >= 0 {
		from++
	}

	for from < to && strings.IndexByte(" \t\r\n", content[to-1]) >= 0 {
		to--
	}

	at = &selected{
		path: path, content: content, fset: token.NewFileSet(), from: from, to: to,
		methodDecls:  snap.MethodDecls,
		createsFiles: s.createsFiles && s.documentChanges,
		prompts:      s.prompts,
	}

	pkg, known, err := snap.PackageOf(path)
	if err != nil {
		return nil, false, err
	}

	if known {
		at.siblings = pkg.View.Sources().Dir(pkg.Dir)
		at.defaultBuild = pkg.View.Config.Key() == analysis.DefaultBuildConfig().Key()
	}

	at.canFill = func(offset int) bool {
		can, err := snap.CanFill(ctx, path, offset)
		if err != nil {
			s.logger.Debug("nothing to fill offered", "file", path, "err", err)
		}

		return can
	}

	at.canDeclare = func(offset int) bool {
		can, err := snap.CanDeclareMember(ctx, path, offset)
		if err != nil {
			s.logger.Debug("nothing to declare offered", "file", path, "err", err)
		}

		return can
	}

	at.errors = sync.OnceValue(func() []navigation.Diagnostic {
		if !known {
			return nil
		}

		found, err := navigation.CompileErrors(ctx, pkg.View, pkg.Dir)
		if err != nil {
			s.logger.Debug("no repairs offered", "file", path, "err", err)
		}

		return slices.DeleteFunc(found, func(d navigation.Diagnostic) bool {
			return d.Path != path || d.Offset > last || d.End < first
		})
	})

	at.file, err = parser.ParseFile(at.fset, path, content, parser.ParseComments)
	if err != nil {
		return nil, false, nil //nolint:nilerr // no actions on a broken file
	}

	at.leaveOutComments()

	return at, true, nil
}

// leaveOutComments draws in a selection that starts or ends with comments to the
// code between them.
func (at *selected) leaveOutComments() {
	var comments []*ast.Comment
	for _, group := range at.file.Comments {
		comments = append(comments, group.List...)
	}

	const space = " \t\r\n"

	for _, c := range comments {
		if at.from < at.to && at.offset(c.Pos()) == at.from {
			rest := at.content[min(at.offset(c.End()), at.to):at.to]
			at.from = at.to - len(bytes.TrimLeft(rest, space))
		}
	}

	for _, c := range slices.Backward(comments) {
		if at.from < at.to && at.offset(c.Pos()) >= at.from && at.offset(c.End()) == at.to {
			at.to = at.from + len(bytes.TrimRight(at.content[at.from:at.offset(c.Pos())], space))
		}
	}
}

func (at *selected) offset(p token.Pos) int { return at.fset.Position(p).Offset }

// holds reports whether the selection lies in n.
func (at *selected) holds(n ast.Node) bool {
	return at.offset(n.Pos()) <= at.from && at.to <= at.offset(n.End())
}

// enclosing returns the nodes that hold the selection, the file first.
func (at *selected) enclosing() []ast.Node {
	var path []ast.Node

	ast.Inspect(at.file, func(n ast.Node) bool {
		if n == nil || n != at.file && !at.holds(n) {
			return false
		}

		path = append(path, n)

		return true
	})

	return path
}

// innermost returns the last node of path that is a T, with its index.
func innermost[T ast.Node](nodes []ast.Node) (node T, index int, ok bool) {
	for i, at := range slices.Backward(nodes) {
		n, is := at.(T)
		if is {
			return n, i, true
		}
	}

	return node, 0, false
}

// planned is a planner that needs nothing from the navigator.
func planned(plan planner) func(context.Context, *navigation.Snapshot) (planner, error) {
	return func(context.Context, *navigation.Snapshot) (planner, error) { return plan, nil }
}

// wholeStatements returns the lines of the statements the selection touches in
// the innermost list that holds it, and the function that has them; or why
// there are none to extract.
func (at *selected) wholeStatements() (first, last int, fn *ast.FuncDecl, why string) {
	const unselected = "select the statements to extract"

	if at.from == at.to {
		return 0, 0, nil, unselected
	}

	var touched []ast.Stmt

	// A clause ends where the next one starts, or at the brace.
	ends := make(map[ast.Stmt]token.Pos)

	ast.Inspect(at.file, func(n ast.Node) bool {
		if d, is := n.(*ast.FuncDecl); is && at.holds(d) {
			fn = d
		}

		var (
			list             []ast.Stmt
			opening, closing token.Pos
		)

		switch n := n.(type) {
		case *ast.BlockStmt:
			list, opening, closing = n.List, n.Lbrace, n.Rbrace

			end := closing
			for _, s := range slices.Backward(list) {
				ends[s], end = end, s.Pos()
			}
		case *ast.CaseClause:
			list, opening, closing = n.Body, n.Colon, ends[n]
		case *ast.CommClause:
			list, opening, closing = n.Body, n.Colon, ends[n]
		default:
			return true
		}

		if at.offset(opening) >= at.from || at.offset(closing) < at.to {
			return true
		}

		// The clauses of a switch or select are no statements to move.
		if len(list) > 0 {
			switch list[0].(type) {
			case *ast.CaseClause, *ast.CommClause:
				return true
			}
		}

		// The lists within this one come later and take its place.
		touched = nil

		for _, s := range list {
			if at.offset(s.Pos()) < at.to && at.from < at.offset(s.End()) {
				touched = append(touched, s)
			}
		}

		return true
	})

	if len(touched) == 0 {
		return 0, 0, nil, unselected
	}

	if fn == nil {
		return 0, 0, nil, "only the statements of a declared function can be extracted"
	}

	start, end := touched[0].Pos(), touched[len(touched)-1].End()
	if !at.ownLines(start, end) {
		return 0, 0, nil, "the statements share a line with other code"
	}

	return at.fset.Position(start).Line, at.fset.Position(end).Line, fn, ""
}

// inBody reports whether the selection lies between the braces of a function body.
func (at *selected) inBody() bool {
	return slices.ContainsFunc(at.enclosing(), func(n ast.Node) bool {
		var body *ast.BlockStmt

		switch n := n.(type) {
		case *ast.FuncDecl:
			body = n.Body
		case *ast.FuncLit:
			body = n.Body
		}

		return body != nil && at.offset(body.Lbrace) < at.from && at.to <= at.offset(body.Rbrace)
	})
}

func extractFunction(at *selected) *refactoring {
	const title = "Extract function"

	first, last, _, why := at.wholeStatements()

	switch {
	case why == "":
	case at.inBody():
		return &refactoring{title: title, disabled: why}
	default:
		return nil
	}

	return &refactoring{title: title, prepare: planned(
		func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
			return engine.ExtractFunction(ws, types.ExtractFunctionRequest{
				SourceFile: at.path, StartLine: first, EndLine: last,
				NewFunctionName: unusedName(engine.WorkspaceSet(), filepath.Dir(at.path), "extracted"),
			})
		})}
}

func extractMethod(at *selected) *refactoring {
	first, last, fn, why := at.wholeStatements()
	if why != "" || fn.Recv == nil || len(fn.Recv.List[0].Names) == 0 {
		return nil
	}

	receiver := receiverName(fn)
	if receiver == "" {
		return nil
	}

	return &refactoring{title: "Extract method of " + receiver, prepare: planned(
		func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
			return engine.ExtractMethod(ws, types.ExtractMethodRequest{
				SourceFile: at.path, StartLine: first, EndLine: last, TargetStruct: receiver,
				NewMethodName: unusedName(engine.WorkspaceSet(), filepath.Dir(at.path), "extracted"),
			})
		})}
}

// receiverName returns the name of the type fn is a method of.
func receiverName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}

	t := fn.Recv.List[0].Type

	for {
		switch e := t.(type) {
		case *ast.StarExpr:
			t = e.X
		case *ast.ParenExpr:
			t = e.X
		case *ast.IndexExpr:
			t = e.X
		case *ast.IndexListExpr:
			t = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}

// selectedValue returns the expression that is selected in a function body and
// that a variable could stand for.
func (at *selected) selectedValue() (expr ast.Expr, nodes []ast.Node, ok bool) {
	if at.from == at.to {
		return nil, nil, false
	}

	path := at.enclosing()

	_, _, inFunction := innermost[*ast.BlockStmt](path)

	for i, n := range path {
		e, is := n.(ast.Expr)
		if is && at.offset(e.Pos()) == at.from && at.offset(e.End()) == at.to {
			// A statement of its own has no value to name.
			if _, statement := path[i-1].(*ast.ExprStmt); !statement {
				expr, nodes = e, path[:i]
			}

			break
		}
	}

	switch expr.(type) {
	case nil, *ast.Ident, *ast.KeyValueExpr:
		return nil, nil, false
	}

	return expr, nodes, inFunction
}

// variableRefactoring is the extraction of expr into a variable that extract plans.
func (at *selected) variableRefactoring(
	title string, expr ast.Expr,
	extract func(*refactor.DefaultEngine, *types.Workspace, types.ExtractVariableRequest) (*types.RefactoringPlan, error),
) *refactoring {
	position := at.fset.Position(expr.Pos())
	text := string(at.content[at.from:at.to])

	return &refactoring{title: title, prepare: planned(
		func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
			return extract(engine, ws, types.ExtractVariableRequest{
				SourceFile: at.path, StartLine: position.Line, EndLine: at.fset.Position(expr.End()).Line,
				Column: position.Column, Expression: text,
				VariableName: unusedName(engine.WorkspaceSet(), filepath.Dir(at.path), "value"),
			})
		})}
}

func extractVariable(at *selected) *refactoring {
	expr, _, ok := at.selectedValue()
	if !ok {
		return nil
	}

	return at.variableRefactoring("Extract variable", expr, (*refactor.DefaultEngine).ExtractVariable)
}

func extractVariableAll(at *selected) *refactoring {
	expr, path, ok := at.selectedValue()
	if !ok {
		return nil
	}

	// The body of the function around it.
	i := slices.IndexFunc(path, func(n ast.Node) bool { _, is := n.(*ast.BlockStmt); return is })
	found := refactor.Occurrences(path[i], expr, func(a, b *ast.Ident) bool { return a.Obj == b.Obj })

	if len(found) < 2 || at.changesBetween(path[i], expr, found[0], found[len(found)-1]) {
		return nil
	}

	title := fmt.Sprintf("Extract variable for all %d occurrences", len(found))

	return at.variableRefactoring(title, expr, (*refactor.DefaultEngine).ExtractVariableAll)
}

// constantLiteral returns the selected literal when a constant may replace it.
func (at *selected) constantLiteral() (*ast.BasicLit, bool) {
	path := at.enclosing()

	lit, i, ok := innermost[*ast.BasicLit](path)
	if !ok {
		return nil, false
	}

	switch parent := path[i-1].(type) {
	case *ast.ImportSpec:
		return nil, false
	case *ast.Field:
		if parent.Tag == lit {
			return nil, false
		}
	}

	// The planner leaves external test packages alone.
	decl, _, ok := innermost[*ast.GenDecl](path)
	if ok && decl.Tok == token.CONST || strings.HasSuffix(at.file.Name.Name, "_test") {
		return nil, false
	}

	return lit, true
}

// constantRefactoring is the extraction of lit, or of every literal equal to it.
func (at *selected) constantRefactoring(title string, lit *ast.BasicLit, selectedOnly bool) *refactoring {
	position := at.fset.Position(lit.Pos())

	return &refactoring{title: title, prepare: planned(
		func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
			return engine.ExtractConstant(ws, types.ExtractConstantRequest{
				SourceFile: at.path, Line: position.Line, Column: position.Column, SelectedOnly: selectedOnly,
				ConstantName: unusedName(engine.WorkspaceSet(), filepath.Dir(at.path), "constant"),
			})
		})}
}

func extractConstant(at *selected) *refactoring {
	lit, ok := at.constantLiteral()
	if !ok {
		return nil
	}

	return at.constantRefactoring("Extract constant for every "+lit.Value+" in the package", lit, false)
}

func extractOneConstant(at *selected) *refactoring {
	lit, ok := at.constantLiteral()
	if !ok || !at.writtenTwice(lit) {
		return nil
	}

	return at.constantRefactoring("Extract constant for this "+lit.Value, lit, true)
}

func extractInterface(at *selected) *refactoring {
	path := at.enclosing()

	spec, _, ok := innermost[*ast.TypeSpec](path)
	if !ok || spec.TypeParams != nil || !at.holds(spec.Name) {
		return nil
	}

	_, ok = spec.Type.(*ast.StructType)
	// A type declared in a function has no methods.
	_, _, local := innermost[*ast.FuncDecl](path)

	if !ok || local || !at.hasMethods(spec.Name.Name) {
		return nil
	}

	name := spec.Name.Name

	return &refactoring{title: "Extract interface of " + name, prepare: planned(
		func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
			_, pkg, err := ws.FindFile(at.path)
			if err != nil {
				return nil, err
			}

			methods := declaredMethods(pkg, name)
			if len(methods) == 0 {
				return nil, errors.New(name + " has no methods")
			}

			return engine.ExtractInterface(ws, types.ExtractInterfaceRequest{
				SourceStruct: name, Methods: methods, SourcePackage: pkg.Path, TargetFile: at.path,
				InterfaceName: unusedName(engine.WorkspaceSet(), pkg.Dir, name+"Interface"),
			})
		})}
}

// declaredMethodNames returns the names of the methods that file declares on name.
func declaredMethodNames(file *ast.File, name string) []string {
	var names []string

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && receiverName(fn) == name && fn.Name.Name != "_" {
			names = append(names, fn.Name.Name)
		}
	}

	return names
}

// declaredMethods returns the exported methods that the files of pkg declare
// on name, or all of them when none is exported.
func declaredMethods(pkg *types.Package, name string) []string {
	var names []string

	for _, f := range pkg.Files {
		names = append(names, declaredMethodNames(f.AST, name)...)
	}

	slices.Sort(names)
	names = slices.Compact(names)
	exported := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return !token.IsExported(n) })

	if len(exported) > 0 {
		return exported
	}

	return names
}

// identifier returns the identifier at the selection and the nodes around it.
func (at *selected) identifier() (*ast.Ident, []ast.Node, bool) {
	path := at.enclosing()

	id, ok := path[len(path)-1].(*ast.Ident)
	if !ok {
		return nil, nil, false
	}

	return id, path[:len(path)-1], true
}

func inlineVariable(at *selected) *refactoring {
	id, path, ok := at.identifier()
	if !ok || id.Obj == nil || id.Obj.Kind != ast.Var {
		return nil
	}

	_, _, inFunction := innermost[*ast.BlockStmt](path)
	if !inFunction {
		return nil
	}

	var name *ast.Ident

	switch decl := id.Obj.Decl.(type) {
	case *ast.AssignStmt:
		if len(decl.Lhs) == 1 && decl.Tok == token.DEFINE {
			name, _ = decl.Lhs[0].(*ast.Ident)
		}
	case *ast.ValueSpec:
		if len(decl.Names) == 1 && len(decl.Values) == 1 {
			name = decl.Names[0]
		}
	}

	if name == nil || name.Obj == nil || at.keepsVariable(name, path) {
		return nil
	}

	position := at.fset.Position(name.Pos())

	return &refactoring{title: "Inline variable " + name.Name, prepare: planned(
		func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
			return engine.InlineVariable(ws, types.InlineVariableRequest{
				VariableName: name.Name, SourceFile: at.path, Line: position.Line, Column: position.Column,
			})
		})}
}

// imports reports whether name is what the file calls an imported package,
// as far as the import's path tells.
func (at *selected) imports(name string) bool {
	return slices.ContainsFunc(at.file.Imports, func(spec *ast.ImportSpec) bool {
		if spec.Name != nil {
			return spec.Name.Name == name
		}

		p, err := strconv.Unquote(spec.Path.Value)

		return err == nil && path.Base(p) == name
	})
}

// calledName returns the identifier that names what call calls, when that may
// be a function of this package or a method.
func (at *selected) calledName(call *ast.CallExpr) *ast.Ident {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if fun.Obj == nil && gotypes.Universe.Lookup(fun.Name) != nil || fun.Obj != nil && fun.Obj.Kind != ast.Fun {
			return nil
		}

		return fun
	case *ast.SelectorExpr:
		// A function of another package is not inlined here.
		x, ok := fun.X.(*ast.Ident)
		if ok && x.Obj == nil && at.imports(x.Name) {
			return nil
		}

		return fun.Sel
	}

	return nil
}

// namedCall is a call with the identifier that names what it calls.
type namedCall struct {
	call *ast.CallExpr
	name *ast.Ident
}

// inlinableCall returns the call whose name has the selection, when what it
// may mean can be inlined there.
func (at *selected) inlinableCall() (namedCall, bool) {
	path := at.enclosing()

	call, _, ok := innermost[*ast.CallExpr](path)
	if !ok || !at.holds(call.Fun) {
		return namedCall{}, false
	}

	name := at.calledName(call)
	if name == nil || at.from < at.offset(name.Pos()) || !at.mayInline(call, name.Name, path) {
		return namedCall{}, false
	}

	return namedCall{call, name}, true
}

// calledTarget returns what the call of name at offset of the file means.
func (at *selected) calledTarget(
	ctx context.Context, snap *navigation.Snapshot, name string, offset int,
) (*navigation.Target, error) {
	target, err := snap.Renameable(ctx, at.path, offset)
	if errors.Is(err, navigation.ErrNotRenameable) {
		return nil, errors.New("cannot inline " + name + ": it is not declared in the workspace")
	}

	return target, err
}

func inlineCall(at *selected) *refactoring {
	call, ok := at.inlinableCall()
	if !ok {
		return nil
	}

	name := call.name
	offset, paren := at.offset(name.Pos()), at.offset(call.call.Lparen)

	return &refactoring{title: "Inline call of " + name.Name, prepare: func(
		ctx context.Context, snap *navigation.Snapshot,
	) (planner, error) {
		target, err := at.calledTarget(ctx, snap, name.Name, offset)
		if err != nil {
			return nil, err
		}

		return func(engine *refactor.DefaultEngine, _ *types.Workspace) (*types.RefactoringPlan, error) {
			if target.Kind == navigation.MethodName {
				return engine.InlineMethodAcrossConfigs(types.InlineMethodRequest{
					MethodName: target.Name, SourceStruct: target.Type, TargetFile: at.path, CallParen: paren,
				})
			}

			if filepath.Dir(at.path) != target.Dir() {
				return nil, errors.New("only a function of the same package can be inlined")
			}

			return engine.InlineFunctionAcrossConfigs(types.InlineFunctionRequest{
				FunctionName: target.Name, SourceFile: target.Declared.Path, TargetFiles: []string{at.path}, CallParen: paren,
			})
		}, nil
	}}
}

// signature is a function declaration with its parameters one by one.
type signature struct {
	fn     *ast.FuncDecl
	params []refactor.Parameter
	names  []*ast.Ident // nil where there is no name
}

// signatureAt returns the declaration whose parameter list has the selection,
// unless it is generic, which the planners refuse.
func (at *selected) signatureAt() (*signature, bool) {
	fn, _, ok := innermost[*ast.FuncDecl](at.enclosing())
	if !ok || !at.holds(fn.Type.Params) || fn.Type.TypeParams != nil {
		return nil, false
	}

	if fn.Recv != nil {
		switch t := ast.Unparen(fn.Recv.List[0].Type).(type) {
		case *ast.IndexExpr, *ast.IndexListExpr:
			return nil, false
		case *ast.StarExpr:
			switch t.X.(type) {
			case *ast.IndexExpr, *ast.IndexListExpr:
				return nil, false
			}
		}
	}

	if at.fixedSignature(fn) {
		return nil, false
	}

	sig := &signature{fn: fn}

	for _, field := range fn.Type.Params.List {
		text := gotypes.ExprString(field.Type)

		if len(field.Names) == 0 {
			sig.params = append(sig.params, refactor.Parameter{Type: text})
			sig.names = append(sig.names, nil)
		}

		for _, name := range field.Names {
			sig.params = append(sig.params, refactor.Parameter{Name: name.Name, Type: text})
			sig.names = append(sig.names, name)
		}
	}

	return sig, true
}

// at returns the index of the parameter whose name has the cursor.
func (s *signature) at(at *selected) (int, bool) {
	i := slices.IndexFunc(s.names, func(n *ast.Ident) bool { return n != nil && at.holds(n) })

	return i, i >= 0
}

// change is the refactoring that gives the function the parameters updated.
func (s *signature) change(at *selected, title, subcommand string, updated func(engine *refactor.DefaultEngine) []refactor.Parameter) *refactoring {
	name := s.fn.Name.Name
	target := &navigation.Target{Name: name, Declared: navigation.Location{Path: at.path}}

	if receiver := receiverName(s.fn); receiver != "" {
		target.Kind, target.Type = navigation.MethodName, receiver
		name = receiver + "." + name
	}

	return &refactoring{title: title, signature: target, prepare: planned(
		func(engine *refactor.DefaultEngine, _ *types.Workspace) (*types.RefactoringPlan, error) {
			return engine.ChangeSignatureAcrossConfigs(refactor.ChangeSignatureRequest{
				FunctionName: name, SourceFile: at.path, NewParams: updated(engine),
				Scope: types.WorkspaceScope, Subcommand: subcommand, NewParamPosition: -1,
			})
		})}
}

func removeParam(at *selected) *refactoring {
	sig, ok := at.signatureAt()
	if !ok {
		return nil
	}

	i, ok := sig.at(at)
	if !ok || at.keepsParameter(sig.fn, i, sig.names[i]) {
		return nil
	}

	return sig.change(at, "Remove parameter "+sig.params[i].Name, "remove_param",
		func(*refactor.DefaultEngine) []refactor.Parameter {
			return slices.Delete(slices.Clone(sig.params), i, i+1)
		})
}

func moveParam(by int, to string) func(at *selected) *refactoring {
	return func(at *selected) *refactoring {
		sig, ok := at.signatureAt()
		if !ok {
			return nil
		}

		i, ok := sig.at(at)
		if !ok || i+by < 0 || i+by >= len(sig.params) || strings.HasPrefix(sig.params[max(i, i+by)].Type, "...") {
			return nil
		}

		return sig.change(at, "Move parameter "+sig.params[i].Name+" "+to, "move_param",
			func(*refactor.DefaultEngine) []refactor.Parameter {
				params := slices.Clone(sig.params)
				params[i], params[i+by] = params[i+by], params[i]

				return params
			})
	}
}

func groupParams(at *selected) *refactoring {
	sig, ok := at.signatureAt()
	if !ok || at.from == at.to {
		return nil
	}

	var grouped []int

	for i, name := range sig.names {
		if name != nil && name.Name != "_" && !strings.HasPrefix(sig.params[i].Type, "...") &&
			at.offset(name.Pos()) < at.to && at.from < at.offset(name.End()) {
			grouped = append(grouped, i)
		}
	}

	if len(grouped) < 2 {
		return nil
	}

	// Exported with the function, so that other packages can write it.
	base := sig.fn.Name.Name + "Params"

	return sig.change(at, "Group parameters into a struct", "group_params",
		func(engine *refactor.DefaultEngine) []refactor.Parameter {
			set, dir := engine.WorkspaceSet(), filepath.Dir(at.path)

			var params []refactor.Parameter

			for i, p := range sig.params {
				switch {
				case i == grouped[0]:
					params = append(params, refactor.Parameter{Name: unusedName(set, dir, "params"), Type: unusedName(set, dir, base)})
				case !slices.Contains(grouped, i):
					params = append(params, p)
				}
			}

			return params
		})
}

func eliminateDotImport(at *selected) *refactoring {
	spec, _, ok := innermost[*ast.ImportSpec](at.enclosing())
	if !ok || spec.Name == nil || spec.Name.Name != "." {
		return nil
	}

	position := at.offset(spec.Pos())

	return &refactoring{title: "Eliminate dot import", prepare: planned(
		func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
			return engine.EliminateDotImport(ws, at.path, position)
		})}
}
