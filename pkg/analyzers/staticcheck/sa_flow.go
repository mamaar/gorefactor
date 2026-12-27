package staticcheck

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
)

// The SA checks of code that has no effect, as far as the order of the
// statements shows it.
var (
	SA4008 = newCheck("SA4008", "loops whose condition never changes", unchangedCondition)
	SA4009 = newCheck("SA4009", "arguments overwritten before they are used", overwrittenArgument)
	SA4010 = newCheck("SA4010", "appends to slices that nothing reads", unreadAppend)
	SA4011 = newCheck("SA4011", "breaks that only end a switch or select", ineffectiveBreak)
	SA4017 = newCheck("SA4017", "discarded results of functions without side effects", discardedResult)
)

// unchangedCondition reports a loop that declares the variable of its condition
// and steps another one.
func unchangedCondition(pass *analysis.Pass, n ast.Node) {
	loop, ok := n.(*ast.ForStmt)
	if !ok {
		return
	}

	cond, ok := loop.Cond.(*ast.BinaryExpr)
	init, also := loop.Init.(*ast.AssignStmt)

	if !ok || !also || init.Tok != token.DEFINE || len(init.Lhs) != 1 {
		return
	}

	step, ok := loop.Post.(*ast.IncDecStmt)
	if !ok {
		return
	}

	v := pass.TypesInfo.Defs[init.Lhs[0].(*ast.Ident)]
	stepped, ok := ast.Unparen(step.X).(*ast.Ident)

	if v == nil || !ok || pass.TypesInfo.Uses[stepped] == v || !mentions(pass, cond, v) {
		return
	}

	// Anything else in the condition may change, and end the loop.
	changes := false

	ast.Inspect(cond, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			changes = changes || !typeinfo.IsBuiltin(pass.TypesInfo, n, "len") && !typeinfo.IsBuiltin(pass.TypesInfo, n, "cap")
		case *ast.UnaryExpr:
			changes = changes || n.Op == token.ARROW
		case *ast.StarExpr, *ast.SelectorExpr, *ast.IndexExpr:
			changes = true
		case *ast.Ident:
			if other, ok := pass.TypesInfo.Uses[n].(*types.Var); ok {
				changes = changes || other.Parent() == other.Pkg().Scope() ||
					writes(pass, loop.Body, other) > 0 || writes(pass, loop.Post, other) > 0
			}
		}

		return !changes
	})

	if !changes && !capturedBelow(pass, loop.Body, v) {
		pass.Reportf(cond.Pos(), "variable in the loop condition never changes, are you incrementing the wrong variable?")
	}
}

func overwrittenArgument(pass *analysis.Pass, n ast.Node) {
	var (
		sig  *ast.FuncType
		body *ast.BlockStmt
	)

	switch fn := n.(type) {
	case *ast.FuncDecl:
		sig, body = fn.Type, fn.Body
	case *ast.FuncLit:
		sig, body = fn.Type, fn.Body
	}

	if body == nil || hasGoto(body) {
		return
	}

	for _, field := range sig.Params.List {
		for _, name := range field.Names {
			v := pass.TypesInfo.Defs[name]
			if v != nil && overwrittenFirst(pass, v, body) {
				pass.Reportf(name.Pos(), "argument %s is overwritten before first use", name.Name)
			}
		}
	}
}

// overwrittenFirst reports whether the first statement of body that refers to v
// gives it a value without reading it.
func overwrittenFirst(pass *analysis.Pass, v types.Object, body *ast.BlockStmt) bool {
	i := slices.IndexFunc(body.List, func(s ast.Stmt) bool { return mentions(pass, s, v) })
	if i < 0 {
		return false
	}

	assign, ok := body.List[i].(*ast.AssignStmt)
	if !ok || assign.Tok != token.ASSIGN && assign.Tok != token.DEFINE {
		return false
	}

	stored := false

	for _, lhs := range assign.Lhs {
		if id, ok := ast.Unparen(lhs).(*ast.Ident); ok && pass.TypesInfo.Uses[id] == v {
			stored = true
		} else if mentions(pass, lhs, v) {
			return false
		}
	}

	return stored && !slices.ContainsFunc(assign.Rhs, func(e ast.Expr) bool { return mentions(pass, e, v) })
}

// emptySlice reports whether e makes a slice that shares no memory.
func emptySlice(pass *analysis.Pass, e ast.Expr) bool {
	switch e := ast.Unparen(e).(type) {
	case *ast.CompositeLit:
		return true
	case *ast.CallExpr:
		return typeinfo.IsBuiltin(pass.TypesInfo, e, "make") || pass.TypesInfo.Types[e.Fun].IsType() && isNil(pass, e.Args[0])
	}

	return isNil(pass, e)
}

// freshSlices returns the local slices that the statement declares.
func freshSlices(pass *analysis.Pass, n ast.Node) []*ast.Ident {
	var names []*ast.Ident

	switch n := n.(type) {
	case *ast.DeclStmt:
		if gen, ok := n.Decl.(*ast.GenDecl); ok && gen.Tok == token.VAR {
			for _, spec := range gen.Specs {
				value := spec.(*ast.ValueSpec)
				if len(value.Values) == 0 {
					names = append(names, value.Names...)
				}
			}
		}
	case *ast.AssignStmt:
		if n.Tok == token.DEFINE && len(n.Lhs) == len(n.Rhs) {
			for i, lhs := range n.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && emptySlice(pass, n.Rhs[i]) {
					names = append(names, id)
				}
			}
		}
	}

	return slices.DeleteFunc(slices.Clone(names), func(id *ast.Ident) bool {
		v := pass.TypesInfo.Defs[id]
		if v == nil {
			return true
		}

		_, slice := v.Type().Underlying().(*types.Slice)

		return !slice
	})
}

func unreadAppend(pass *analysis.Pass, n ast.Node) {
	fn, ok := n.(*ast.FuncDecl)
	if !ok || fn.Body == nil {
		return
	}

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		for _, name := range freshSlices(pass, n) {
			for _, call := range onlyAppended(pass, fn.Body, pass.TypesInfo.Defs[name]) {
				pass.Reportf(call.Pos(), "this result of append is never used, except maybe in other appends")
			}
		}

		return true
	})
}

// onlyAppended returns the appends to v if nothing else refers to it, else nil.
func onlyAppended(pass *analysis.Pass, body *ast.BlockStmt, v types.Object) []*ast.CallExpr {
	var appends []*ast.CallExpr

	expected := make(map[*ast.Ident]bool)
	other := false

	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if n.Tok != token.ASSIGN || len(n.Lhs) != 1 || len(n.Rhs) != 1 {
				return true
			}

			lhs, ok := n.Lhs[0].(*ast.Ident)
			call, also := n.Rhs[0].(*ast.CallExpr)

			if !ok || !also || pass.TypesInfo.Uses[lhs] != v || !typeinfo.IsBuiltin(pass.TypesInfo, call, "append") {
				return true
			}

			if first, ok := call.Args[0].(*ast.Ident); ok && pass.TypesInfo.Uses[first] == v {
				expected[lhs], expected[first] = true, true

				appends = append(appends, call)
			}
		case *ast.Ident:
			other = other || pass.TypesInfo.Uses[n] == v && !expected[n]
		}

		return !other
	})

	if other {
		return nil
	}

	return appends
}

// tailBreaks returns the unlabeled breaks that are the last thing list does.
func tailBreaks(list []ast.Stmt) []*ast.BranchStmt {
	if len(list) == 0 {
		return nil
	}

	switch last := list[len(list)-1].(type) {
	case *ast.BranchStmt:
		if last.Tok == token.BREAK && last.Label == nil {
			return []*ast.BranchStmt{last}
		}
	case *ast.BlockStmt:
		return tailBreaks(last.List)
	case *ast.IfStmt:
		breaks := tailBreaks(last.Body.List)
		if last.Else != nil {
			breaks = append(breaks, tailBreaks([]ast.Stmt{last.Else})...)
		}

		return breaks
	}

	return nil
}

func ineffectiveBreak(pass *analysis.Pass, n ast.Node) {
	var loop *ast.BlockStmt

	switch n := n.(type) {
	case *ast.ForStmt:
		loop = n.Body
	case *ast.RangeStmt:
		loop = n.Body
	default:
		return
	}

	ast.Inspect(loop, func(n ast.Node) bool {
		var clauses *ast.BlockStmt

		switch n := n.(type) {
		// An inner loop is visited on its own.
		case *ast.ForStmt, *ast.RangeStmt, *ast.FuncLit:
			return false
		case *ast.SwitchStmt:
			clauses = n.Body
		case *ast.TypeSwitchStmt:
			clauses = n.Body
		case *ast.SelectStmt:
			clauses = n.Body
		default:
			return true
		}

		for _, clause := range clauses.List {
			list := statements(clause)
			// A break alone says that the case does nothing.
			if len(list) == 1 {
				if _, alone := list[0].(*ast.BranchStmt); alone {
					continue
				}
			}

			for _, b := range tailBreaks(list) {
				pass.Reportf(b.Pos(), "ineffective break statement. Did you mean to break out of the outer loop?")
			}
		}

		return true
	})
}

// pureFunctions holds functions of the standard library that do nothing but
// return a result, and that go vet's unusedresult leaves alone.
var pureFunctions = func() map[string]bool {
	pure := make(map[string]bool)

	for prefix, names := range map[string]string{
		"strings.": "Compare Contains ContainsAny ContainsRune Count EqualFold Fields HasPrefix HasSuffix Index " +
			"IndexAny IndexByte IndexRune Join LastIndex LastIndexAny LastIndexByte Repeat Replace ReplaceAll Split " +
			"SplitAfter SplitAfterN SplitN Title ToLower ToTitle ToUpper ToValidUTF8 Trim TrimLeft TrimPrefix " +
			"TrimRight TrimSpace TrimSuffix",
		"bytes.": "Compare Contains ContainsAny ContainsRune Count Equal EqualFold Fields HasPrefix HasSuffix Index " +
			"IndexAny IndexByte IndexRune Join LastIndex LastIndexAny LastIndexByte Repeat Replace ReplaceAll Split " +
			"SplitAfter SplitAfterN SplitN Title ToLower ToTitle ToUpper ToValidUTF8 Trim TrimLeft TrimPrefix " +
			"TrimRight TrimSpace TrimSuffix",
		"strconv.":             "FormatBool FormatFloat FormatInt FormatUint Itoa Quote QuoteRune",
		"(*strings.Replacer).": "Replace",
		"(time.Time).":         "Add AddDate Round Sub Truncate UTC",
	} {
		for name := range strings.FieldsSeq(names) {
			pure[prefix+name] = true
		}
	}

	return pure
}()

// discardedResult reports calls of pure functions as statements, but for those
// in benchmarks, which call them to time them.
func discardedResult(pass *analysis.Pass, n ast.Node) {
	fn, ok := n.(*ast.FuncDecl)
	if !ok || fn.Body == nil || takesBenchmark(pass, fn.Type) {
		return
	}

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		var call *ast.CallExpr

		switch n := n.(type) {
		case *ast.FuncLit:
			return !takesBenchmark(pass, n.Type)
		case *ast.ExprStmt:
			call, _ = n.X.(*ast.CallExpr)
		case *ast.GoStmt:
			call = n.Call
		case *ast.DeferStmt:
			call = n.Call
		}

		if call != nil && pureFunctions[typeinfo.CalleeName(pass.TypesInfo, call)] {
			pass.Reportf(call.Pos(), "%s doesn't have side effects and its return value is ignored",
				typeutil.Callee(pass.TypesInfo, call).Name())
		}

		return true
	})
}

func takesBenchmark(pass *analysis.Pass, fn *ast.FuncType) bool {
	return slices.ContainsFunc(fn.Params.List, func(field *ast.Field) bool {
		ptr, ok := pass.TypesInfo.TypeOf(field.Type).(*types.Pointer)

		return ok && isNamed(ptr.Elem(), "testing", "B")
	})
}
