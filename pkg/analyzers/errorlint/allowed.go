package errorlint

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

// returnedUnwrapped maps a sentinel error to the functions documented to return
// it as it is. A method is named after the type it is called on.
var returnedUnwrapped = map[string][]string{
	"io.EOF": slices.Concat(
		[]string{
			"(io.Reader).Read", "(io.ReadCloser).Read", "(io.ReaderAt).ReadAt", "io.ReadAtLeast", "io.ReadFull",
			"(*io.LimitedReader).Read", "(*archive/tar.Reader).Next", "(*archive/tar.Reader).Read",
			"(*encoding/csv.Reader).Read", "(*encoding/json.Decoder).Decode", "(*encoding/json.Decoder).Token",
			"(*mime/multipart.Reader).NextPart", "(*mime/multipart.Reader).NextRawPart",
		},
		methods("*io.SectionReader", "Read", "ReadAt"),
		methods("*os.File", "Read", "ReadAt", "ReadDir", "Readdir", "Readdirnames"),
		methods("*bytes.Buffer", "Read", "ReadByte", "ReadRune", "ReadString", "ReadBytes"),
		methods("*bytes.Reader", "Read", "ReadAt", "ReadByte", "ReadRune"),
		methods("*strings.Reader", "Read", "ReadAt", "ReadByte", "ReadRune"),
		methods("*bufio.Reader", "Read", "ReadByte", "ReadString", "ReadBytes", "ReadSlice", "ReadLine", "Peek", "Discard"),
	),
	"io.ErrShortBuffer":   {"io.ReadAtLeast"},
	"io.ErrUnexpectedEOF": {"io.ReadAtLeast", "io.ReadFull"},
	"io.ErrClosedPipe":    {"(*io.PipeWriter).Write"},
	"net/http.ErrServerClosed": slices.Concat(
		[]string{"net/http.ListenAndServe", "net/http.ListenAndServeTLS", "net/http.Serve", "net/http.ServeTLS"},
		methods("*net/http.Server", "ListenAndServe", "ListenAndServeTLS", "Serve", "ServeTLS"),
	),
	"database/sql.ErrNoRows":   {"(*database/sql.Row).Scan"},
	"context.Canceled":         {"(context.Context).Err"},
	"context.DeadlineExceeded": {"(context.Context).Err"},
}

// systemCalls are the packages whose errno values come back as they are.
var systemCalls = []string{"syscall", "golang.org/x/sys/unix"}

func methods(recv string, names ...string) []string {
	full := make([]string, len(names))
	for i, name := range names {
		full[i] = "(" + recv + ")." + name
	}

	return full
}

// unwrapped reports whether err holds nothing but what functions return that
// are documented to return sentinel unwrapped.
func (c *checker) unwrapped(err, sentinel ast.Expr) bool {
	var id *ast.Ident

	switch s := ast.Unparen(sentinel).(type) {
	case *ast.Ident:
		id = s
	case *ast.SelectorExpr:
		id = s.Sel
	default:
		return false
	}

	obj := c.pass.TypesInfo.Uses[id]
	if obj == nil || obj.Pkg() == nil || obj.Parent() != obj.Pkg().Scope() {
		return false
	}

	allowed := func(fn *types.Func, name string) bool {
		if slices.Contains(systemCalls, obj.Pkg().Path()) {
			return fn.Pkg() != nil && slices.Contains(systemCalls, fn.Pkg().Path())
		}

		return slices.Contains(returnedUnwrapped[obj.Pkg().Path()+"."+obj.Name()], strings.ReplaceAll(name, "vendor/", ""))
	}

	return c.comesFrom(err, allowed, make(map[types.Object]bool))
}

func (c *checker) comesFrom(e ast.Expr, allowed func(*types.Func, string) bool, seen map[types.Object]bool) bool {
	switch e := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		fn, ok := typeutil.Callee(c.pass.TypesInfo, e).(*types.Func)

		return ok && allowed(fn, c.calleeName(e, fn))
	case *ast.Ident:
		obj := c.pass.TypesInfo.Uses[e]
		if seen[obj] {
			return true
		}

		seen[obj] = true

		return len(c.sources[obj]) > 0 && !slices.ContainsFunc(c.sources[obj], func(src ast.Expr) bool {
			return !c.comesFrom(src, allowed, seen)
		})
	}

	return false
}

// assignments maps each variable to the expressions assigned to it. A call
// with several results is the source of all of them. nil, sentinels and values
// made in place are left out: they hold nothing wrapped, and say nothing of
// where the variable is from.
func assignments(pass *analysis.Pass) map[types.Object][]ast.Expr {
	sources := make(map[types.Object][]ast.Expr)

	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok || (assign.Tok != token.ASSIGN && assign.Tok != token.DEFINE) {
				return true
			}

			for i, lhs := range assign.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}

				rhs := assign.Rhs[min(i, len(assign.Rhs)-1)]
				if obj := pass.TypesInfo.ObjectOf(id); obj != nil && !isSentinel(pass.TypesInfo, rhs) && !madeInPlace(pass.TypesInfo, rhs) {
					sources[obj] = append(sources[obj], rhs)
				}
			}

			return true
		})
	}

	return sources
}

// calleeName is fn.FullName with a method's receiver as the call has it.
func (c *checker) calleeName(call *ast.CallExpr, fn *types.Func) string {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || c.pass.TypesInfo.Selections[sel] == nil {
		return fn.FullName()
	}

	recv := types.Unalias(c.pass.TypesInfo.Selections[sel].Recv())

	// A pointer method called on a variable takes its address.
	if _, ok := recv.Underlying().(*types.Struct); ok {
		if _, ok := fn.Signature().Recv().Type().(*types.Pointer); ok {
			recv = types.NewPointer(recv)
		}
	}

	return "(" + types.TypeString(recv, nil) + ")." + fn.Name()
}

// isSentinel reports whether e is nil or a package's error variable.
func isSentinel(info *types.Info, e ast.Expr) bool {
	var obj types.Object

	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		obj = info.Uses[e]
	case *ast.SelectorExpr:
		obj = info.Uses[e.Sel]
	}

	if _, ok := obj.(*types.Nil); ok {
		return true
	}

	v, ok := obj.(*types.Var)

	return ok && v.Pkg() != nil && v.Parent() == v.Pkg().Scope()
}

// madeInPlace reports whether e is a composite literal, or its address, of a
// type that has no Unwrap method.
func madeInPlace(info *types.Info, e ast.Expr) bool {
	x := ast.Unparen(e)
	if addr, ok := x.(*ast.UnaryExpr); ok && addr.Op == token.AND {
		x = ast.Unparen(addr.X)
	}

	_, literal := x.(*ast.CompositeLit)

	return literal && types.NewMethodSet(info.TypeOf(e)).Lookup(nil, "Unwrap") == nil
}
