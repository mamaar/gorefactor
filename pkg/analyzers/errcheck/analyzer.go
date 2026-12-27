// Package errcheck finds errors that a call drops.
package errcheck

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

// Analyzer reports calls made as a statement, by go or by defer whose results
// hold an error, and errors received from a channel and dropped. Functions
// documented never to fail are left out. An error assigned to _ counts as
// handled.
var Analyzer = &analysis.Analyzer{
	Name: "errcheck",
	Doc:  "detects unchecked errors",
	Run:  run,
}

// neverFail lists the functions whose error is always nil.
var neverFail = map[string]bool{
	"fmt.Print": true, "fmt.Printf": true, "fmt.Println": true,
	"crypto/rand.Read": true, "math/rand.Read": true, "(*math/rand.Rand).Read": true,
	"(*bytes.Buffer).Write": true, "(*bytes.Buffer).WriteByte": true,
	"(*bytes.Buffer).WriteRune": true, "(*bytes.Buffer).WriteString": true,
	"(*strings.Builder).Write": true, "(*strings.Builder).WriteByte": true,
	"(*strings.Builder).WriteRune": true, "(*strings.Builder).WriteString": true,
	"(*hash/maphash.Hash).Write": true, "(*hash/maphash.Hash).WriteByte": true,
	"(*hash/maphash.Hash).WriteString": true,
	"(*crypto/sha3.SHA3).Write":        true,
	"(*crypto/sha3.SHAKE).Write":       true, "(*crypto/sha3.SHAKE).Read": true,
	"(*io.PipeReader).CloseWithError": true, "(*io.PipeWriter).CloseWithError": true,
}

var errorType = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ExprStmt:
				switch x := ast.Unparen(n.X).(type) {
				case *ast.CallExpr:
					check(pass, x)
				case *ast.UnaryExpr:
					if x.Op == token.ARROW && isError(pass.TypesInfo.TypeOf(x)) {
						pass.Reportf(x.OpPos, "unchecked error")
					}
				}
			case *ast.GoStmt:
				check(pass, n.Call)
			case *ast.DeferStmt:
				check(pass, n.Call)
			}

			return true
		})
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

func check(pass *analysis.Pass, call *ast.CallExpr) {
	if returnsError(pass.TypesInfo, call) && !excluded(pass.TypesInfo, call) {
		pass.Reportf(call.Lparen, "unchecked error")
	}
}

func returnsError(info *types.Info, call *ast.CallExpr) bool {
	// What a recovered panic carried is often an error.
	if b, ok := typeutil.Callee(info, call).(*types.Builtin); ok {
		return b.Name() == "recover"
	}

	if info.Types[call.Fun].IsType() {
		return false
	}

	switch t := info.TypeOf(call).(type) {
	case nil:
		return false
	case *types.Tuple:
		for v := range t.Variables() {
			if isError(v.Type()) {
				return true
			}
		}

		return false
	default:
		return isError(t)
	}
}

func isError(t types.Type) bool {
	return types.Implements(types.Unalias(t), errorType)
}

func excluded(info *types.Info, call *ast.CallExpr) bool {
	fn, ok := typeutil.Callee(info, call).(*types.Func)
	if !ok {
		return false
	}

	switch name := fn.FullName(); name {
	case "fmt.Fprint", "fmt.Fprintf", "fmt.Fprintln":
		return cannotFail(info, call.Args[0])
	default:
		return neverFail[name] || (fn.Name() == "Write" && writesHash(info, call))
	}
}

// cannotFail reports whether writing to w is as good as sure to succeed.
func cannotFail(info *types.Info, w ast.Expr) bool {
	if sel, ok := ast.Unparen(w).(*ast.SelectorExpr); ok {
		v, ok := info.Uses[sel.Sel].(*types.Var)
		if ok && v.Pkg() != nil && v.Pkg().Path() == "os" && v.Name() == "Stderr" {
			return true
		}
	}

	t := info.TypeOf(w)
	if t == nil {
		return false
	}

	name := types.TypeString(types.Unalias(t), nil)

	return name == "*bytes.Buffer" || name == "*strings.Builder"
}

// writesHash reports whether call is a Write through hash.Hash or an interface
// that embeds it, which the interface documents never to fail.
func writesHash(info *types.Info, call *ast.CallExpr) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}

	selection := info.Selections[sel]
	if selection == nil {
		return false
	}

	// Follow the embedded fields to the value whose method is called.
	recv := selection.Recv()

	for _, i := range selection.Index()[:len(selection.Index())-1] {
		if ptr, ok := recv.Underlying().(*types.Pointer); ok {
			recv = ptr.Elem()
		}

		recv = recv.Underlying().(*types.Struct).Field(i).Type()
	}

	return isHash(recv)
}

func isHash(t types.Type) bool {
	t = types.Unalias(t)
	if types.TypeString(t, nil) == "hash.Hash" {
		return true
	}

	iface, ok := t.Underlying().(*types.Interface)

	return ok && slices.ContainsFunc(slices.Collect(iface.EmbeddedTypes()), isHash)
}
