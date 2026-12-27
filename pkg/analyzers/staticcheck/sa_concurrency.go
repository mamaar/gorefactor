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

// The SA checks of locks, tests, deferred calls and loops that cannot do what
// they say.
var (
	SA2001 = newCheck("SA2001", "critical sections with nothing in them", emptyCriticalSection)
	SA2003 = newCheck("SA2003", "deferred Lock calls that are meant to unlock", deferredLock)
	SA3001 = newCheck("SA3001", "assignments to b.N", assignedN)
	SA5000 = newCheck("SA5000", "assignments to nil maps", nilMapAssignment)
	SA5001 = newCheck("SA5001", "Close deferred before the error is checked", earlyClose)
	SA5002 = newCheck("SA5002", "empty loops that spin", spinningLoop)
	SA5003 = newCheck("SA5003", "defers in loops that never end", unreachableDefers)
	SA5004 = newCheck("SA5004", "loops around a select with an empty default", spinningSelect)
	SA5005 = callCheck("SA5005", "finalizers that keep their object alive", capturingFinalizer)
	SA5007 = newCheck("SA5007", "functions that always call themselves", endlessRecursion)
	SA9001 = newCheck("SA9001", "defers in loops over channels", deferInChannelLoop)
	SA9010 = newCheck("SA9010", "deferred calls whose returned function is not called", uncalledResult)
)

// statements returns the statement list that n holds, else nil.
func statements(n ast.Node) []ast.Stmt {
	switch n := n.(type) {
	case *ast.BlockStmt:
		return n.List
	case *ast.CaseClause:
		return n.Body
	case *ast.CommClause:
		return n.Body
	}

	return nil
}

// lockCall returns the source of the receiver and the name of the method that e
// calls, if it takes and returns nothing.
func lockCall(pass *analysis.Pass, e ast.Expr) (recv, method string) {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return "", ""
	}

	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	sig, _ := pass.TypesInfo.TypeOf(call.Fun).(*types.Signature)

	if !ok || sig == nil || sig.Results().Len() != 0 || !inert(sel.X) {
		return "", ""
	}

	return types.ExprString(sel.X), sel.Sel.Name
}

func exprOf(s ast.Stmt) ast.Expr {
	if e, ok := s.(*ast.ExprStmt); ok {
		return e.X
	}

	return nil
}

func emptyCriticalSection(pass *analysis.Pass, n ast.Node) {
	list := statements(n)
	for i := 1; i < len(list); i++ {
		recv, lock := lockCall(pass, exprOf(list[i-1]))
		other, unlock := lockCall(pass, exprOf(list[i]))

		if recv != "" && recv == other && (lock == "Lock" && unlock == "Unlock" || lock == "RLock" && unlock == "RUnlock") {
			pass.Reportf(list[i].Pos(), "empty critical section")
		}
	}
}

func deferredLock(pass *analysis.Pass, n ast.Node) {
	list := statements(n)
	for i := 1; i < len(list); i++ {
		deferred, ok := list[i].(*ast.DeferStmt)
		if !ok {
			continue
		}

		recv, lock := lockCall(pass, exprOf(list[i-1]))
		other, again := lockCall(pass, deferred.Call)

		if recv != "" && recv == other && lock == again && (lock == "Lock" || lock == "RLock") {
			pass.Reportf(deferred.Pos(), "deferring %s right after having locked already; did you mean to defer %s?",
				lock, strings.Replace(lock, "Lock", "Unlock", 1))
		}
	}
}

func assignedN(pass *analysis.Pass, n ast.Node) {
	var targets []ast.Expr

	switch n := n.(type) {
	case *ast.AssignStmt:
		targets = n.Lhs
	case *ast.IncDecStmt:
		targets = []ast.Expr{n.X}
	}

	for _, target := range targets {
		sel, ok := ast.Unparen(target).(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "N" {
			continue
		}

		if ptr, ok := pass.TypesInfo.TypeOf(sel.X).(*types.Pointer); ok && isNamed(ptr.Elem(), "testing", "B") {
			pass.Reportf(n.Pos(), "should not assign to b.N")
		}
	}
}

// mentions reports whether something below n refers to v.
func mentions(pass *analysis.Pass, n ast.Node, v types.Object) bool {
	found := false

	ast.Inspect(n, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			found = found || pass.TypesInfo.Uses[id] == v
		}

		return !found
	})

	return found
}

// capturedBelow reports whether a function literal below n refers to v.
func capturedBelow(pass *analysis.Pass, n ast.Node, v types.Object) bool {
	found := false

	ast.Inspect(n, func(n ast.Node) bool {
		if f, ok := n.(*ast.FuncLit); ok {
			found = found || mentions(pass, f, v)
		}

		return !found
	})

	return found
}

// hasGoto reports whether body jumps with goto, which makes the order of
// its statements say little.
func hasGoto(body *ast.BlockStmt) bool {
	found := false

	ast.Inspect(body, func(n ast.Node) bool {
		if b, ok := n.(*ast.BranchStmt); ok {
			found = found || b.Tok == token.GOTO
		}

		return !found
	})

	return found
}

func nilMapAssignment(pass *analysis.Pass, n ast.Node) {
	var body *ast.BlockStmt

	switch fn := n.(type) {
	case *ast.FuncDecl:
		body = fn.Body
	case *ast.FuncLit:
		body = fn.Body
	}

	if body == nil || hasGoto(body) {
		return
	}

	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}

		list := statements(n)
		for i, stmt := range list {
			for _, m := range nilMaps(pass, stmt) {
				storedWhileNil(pass, m, list[i+1:])
			}
		}

		return true
	})
}

// nilMaps returns the maps that stmt declares without a value.
func nilMaps(pass *analysis.Pass, stmt ast.Stmt) []types.Object {
	decl, ok := stmt.(*ast.DeclStmt)
	if !ok {
		return nil
	}

	gen, ok := decl.Decl.(*ast.GenDecl)
	if !ok || gen.Tok != token.VAR {
		return nil
	}

	var maps []types.Object

	for _, spec := range gen.Specs {
		value, ok := spec.(*ast.ValueSpec)
		if !ok || len(value.Values) != 0 {
			continue
		}

		for _, name := range value.Names {
			if v := pass.TypesInfo.Defs[name]; v != nil && name.Name != "_" {
				if _, ok := v.Type().Underlying().(*types.Map); ok {
					maps = append(maps, v)
				}
			}
		}
	}

	return maps
}

// storedWhileNil reports the stores into m in the statements before the first
// that may give it a value.
func storedWhileNil(pass *analysis.Pass, m types.Object, rest []ast.Stmt) {
	for _, stmt := range rest {
		if writes(pass, stmt, m) > 0 || capturedBelow(pass, stmt, m) {
			return
		}

		ast.Inspect(stmt, func(n ast.Node) bool {
			var targets []ast.Expr

			switch n := n.(type) {
			case *ast.AssignStmt:
				targets = n.Lhs
			case *ast.IncDecStmt:
				targets = []ast.Expr{n.X}
			}

			for _, target := range targets {
				index, ok := ast.Unparen(target).(*ast.IndexExpr)
				if !ok {
					continue
				}

				if id, ok := ast.Unparen(index.X).(*ast.Ident); ok && pass.TypesInfo.Uses[id] == m {
					pass.Reportf(target.Pos(), "assignment to nil map")
				}
			}

			return true
		})
	}
}

// earlyClose reports x.Close deferred between a call that returns x and an
// error, and whatever looks at the error. go vet's httpresponse has net/http's.
func earlyClose(pass *analysis.Pass, n ast.Node) {
	list := statements(n)
	for i := 1; i < len(list); i++ {
		assign, ok := list[i-1].(*ast.AssignStmt)
		deferred, also := list[i].(*ast.DeferStmt)

		if !ok || !also || len(assign.Lhs) != 2 || len(assign.Rhs) != 1 {
			continue
		}

		call, ok := assign.Rhs[0].(*ast.CallExpr)
		value, _ := assign.Lhs[0].(*ast.Ident)
		failure, _ := assign.Lhs[1].(*ast.Ident)

		if !ok || value == nil || failure == nil || value.Name == "_" || failure.Name == "_" ||
			!types.Identical(pass.TypesInfo.TypeOf(failure), types.Universe.Lookup("error").Type()) ||
			strings.Contains(typeinfo.CalleeName(pass.TypesInfo, call), "net/http.") {
			continue
		}

		closer, ok := ast.Unparen(deferred.Call.Fun).(*ast.SelectorExpr)
		if !ok || closer.Sel.Name != "Close" || root(closer.X) == nil ||
			pass.TypesInfo.ObjectOf(root(closer.X)) != pass.TypesInfo.ObjectOf(value) {
			continue
		}

		pass.Reportf(deferred.Pos(), "should check error returned from %s before deferring %s",
			types.ExprString(call.Fun), types.ExprString(deferred.Call.Fun))
	}
}

// root returns the variable that a chain of selectors starts at, else nil.
func root(e ast.Expr) *ast.Ident {
	for {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident:
			return x
		case *ast.SelectorExpr:
			e = x.X
		default:
			return nil
		}
	}
}

func spinningLoop(pass *analysis.Pass, n ast.Node) {
	loop, ok := n.(*ast.ForStmt)
	if ok && loop.Init == nil && loop.Cond == nil && loop.Post == nil && len(loop.Body.List) == 0 {
		pass.Reportf(loop.Pos(), "this loop will spin, using 100%% CPU")
	}
}

// exitsLoop reports whether something in body may get out of the loop around it in
// a way that runs deferred calls.
func exitsLoop(pass *analysis.Pass, body *ast.BlockStmt) bool {
	found := false

	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			found = true
		case *ast.BranchStmt:
			// A break may belong to a switch inside the loop; that is not told apart.
			found = found || n.Tok == token.BREAK || n.Tok == token.GOTO || n.Label != nil
		case *ast.CallExpr:
			name := typeinfo.CalleeName(pass.TypesInfo, n)
			found = found || typeinfo.IsBuiltin(pass.TypesInfo, n, "panic") || name == "runtime.Goexit" ||
				strings.HasPrefix(name, "(*testing.common).") || strings.HasPrefix(name, "(testing.TB).")
		}

		return !found
	})

	return found
}

// deferIn returns the first defer of the function in body, else nil.
func deferIn(body *ast.BlockStmt) *ast.DeferStmt {
	var deferred *ast.DeferStmt

	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.DeferStmt:
			if deferred == nil {
				deferred = n
			}
		}

		return deferred == nil
	})

	return deferred
}

func unreachableDefers(pass *analysis.Pass, n ast.Node) {
	loop, ok := n.(*ast.ForStmt)
	if !ok || loop.Cond != nil || exitsLoop(pass, loop.Body) {
		return
	}

	if deferred := deferIn(loop.Body); deferred != nil {
		pass.Reportf(deferred.Pos(), "defers in this infinite loop will never run")
	}
}

func deferInChannelLoop(pass *analysis.Pass, n ast.Node) {
	loop, ok := n.(*ast.RangeStmt)
	if !ok {
		return
	}

	if _, ok := pass.TypesInfo.TypeOf(loop.X).Underlying().(*types.Chan); !ok || exitsLoop(pass, loop.Body) {
		return
	}

	if deferred := deferIn(loop.Body); deferred != nil {
		pass.Reportf(deferred.Pos(), "defers in this range loop won't run unless the channel gets closed")
	}
}

func spinningSelect(pass *analysis.Pass, n ast.Node) {
	loop, ok := n.(*ast.ForStmt)
	if !ok || loop.Init != nil || loop.Cond != nil || loop.Post != nil || len(loop.Body.List) != 1 {
		return
	}

	selected, ok := loop.Body.List[0].(*ast.SelectStmt)
	if !ok {
		return
	}

	for _, clause := range selected.Body.List {
		if c, ok := clause.(*ast.CommClause); ok && c.Comm == nil && len(c.Body) == 0 {
			pass.Reportf(c.Pos(), "should not have an empty default case in a for+select loop; the loop will spin")
		}
	}
}

func capturingFinalizer(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	if fn != "runtime.SetFinalizer" {
		return
	}

	id, ok := ast.Unparen(call.Args[0]).(*ast.Ident)

	given := ast.Unparen(call.Args[1])
	if name, named := given.(*ast.Ident); named {
		given = onlyValue(pass, name)
	}

	finalizer, also := given.(*ast.FuncLit)

	if ok && also && mentions(pass, finalizer, pass.TypesInfo.Uses[id]) {
		pass.Reportf(call.Pos(), "the finalizer closes over the object, preventing the finalizer from ever running")
	}
}

// endlessRecursion reports a call of a function to itself that is reached
// before anything that could leave the function.
func endlessRecursion(pass *analysis.Pass, n ast.Node) {
	fn, ok := n.(*ast.FuncDecl)
	if !ok || fn.Body == nil {
		return
	}

	for _, stmt := range fn.Body.List {
		var values []ast.Expr

		switch stmt := stmt.(type) {
		case *ast.ExprStmt:
			values = []ast.Expr{stmt.X}
		case *ast.ReturnStmt:
			values = stmt.Results
		case *ast.AssignStmt:
			values = stmt.Rhs
		case *ast.IncDecStmt:
		default:
			return
		}

		for _, value := range values {
			first := firstEffect(pass, value)
			if call, ok := first.(*ast.CallExpr); ok && callsItself(pass, fn, call) {
				pass.Reportf(call.Pos(), "infinite recursive call")
			}

			if first != nil {
				return
			}
		}

		if !harmless(stmt) {
			return
		}
	}
}

// firstEffect returns the first thing that evaluating e is sure to do and that
// may not come back: a call, else whatever might panic or block.
func firstEffect(pass *analysis.Pass, e ast.Expr) ast.Node {
	var first ast.Node

	ast.Inspect(e, func(n ast.Node) bool {
		if first != nil {
			return false
		}

		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.BinaryExpr:
			// What follows && and || may not be evaluated.
			if n.Op == token.LAND || n.Op == token.LOR {
				first = firstEffect(pass, n.X)
				if first == nil && !inert(n.Y) {
					first = n
				}

				return false
			}
		case *ast.CallExpr:
			// Its arguments are evaluated before it is.
			for _, arg := range slices.Concat([]ast.Expr{n.Fun}, n.Args) {
				if first == nil {
					first = firstEffect(pass, arg)
				}
			}

			if first == nil && !pass.TypesInfo.Types[n.Fun].IsType() && !typeinfo.IsBuiltin(pass.TypesInfo, n, "len") && !typeinfo.IsBuiltin(pass.TypesInfo, n, "cap") {
				first = n
			}

			return false
		case *ast.UnaryExpr:
			if n.Op == token.ARROW {
				first = n
			}
		}

		return true
	})

	return first
}

// harmless reports whether stmt cannot panic: it works on plain variables.
func harmless(stmt ast.Stmt) bool {
	harmless := true

	ast.Inspect(stmt, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr, *ast.IndexExpr, *ast.SliceExpr, *ast.StarExpr, *ast.TypeAssertExpr, *ast.CallExpr:
			harmless = false
		case *ast.BinaryExpr:
			harmless = harmless && n.Op != token.QUO && n.Op != token.REM
		case *ast.AssignStmt:
			harmless = harmless && n.Tok != token.QUO_ASSIGN && n.Tok != token.REM_ASSIGN
		}

		return harmless
	})

	return harmless
}

// callsItself reports whether call calls fn, a method on the same receiver.
func callsItself(pass *analysis.Pass, fn *ast.FuncDecl, call *ast.CallExpr) bool {
	called, ok := typeutil.Callee(pass.TypesInfo, call).(*types.Func)
	if !ok || called.Origin() != pass.TypesInfo.Defs[fn.Name] {
		return false
	}

	if fn.Recv == nil {
		return true
	}

	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || len(fn.Recv.List[0].Names) == 0 {
		return false
	}

	id, ok := ast.Unparen(sel.X).(*ast.Ident)
	recv := pass.TypesInfo.Defs[fn.Recv.List[0].Names[0]]

	return ok && pass.TypesInfo.Uses[id] == recv && writes(pass, fn.Body, recv) == 0
}

func uncalledResult(pass *analysis.Pass, n ast.Node) {
	deferred, ok := n.(*ast.DeferStmt)
	if !ok {
		return
	}

	sig, ok := pass.TypesInfo.TypeOf(deferred.Call).(*types.Signature)
	if ok && sig.Params().Len() == 0 && sig.Results().Len() == 0 {
		pass.Reportf(deferred.Pos(), "deferred return function not called")
	}
}
