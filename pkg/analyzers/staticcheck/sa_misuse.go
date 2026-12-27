package staticcheck

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"net/textproto"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
)

// The SA checks of calls and values whose types show that they are misused.
var (
	SA1008 = newCheck("SA1008", "header keys that are not canonical", headerKeys)
	SA1012 = callCheck("SA1012", "nil given as a context", nilContext)
	SA1021 = callCheck("SA1021", "net.IPs compared with bytes.Equal", comparedIPs)
	SA1023 = newCheck("SA1023", "Write methods that change their buffer", changedBuffer)
	SA1025 = newCheck("SA1025", "buffers of timers drained after Reset", drainedReset)
	SA1026 = callCheck("SA1026", "channels and functions given to a marshaler", unsupportedMarshal)
	SA1027 = callCheck("SA1027", "atomic access to unaligned 64-bit fields", unalignedAtomic)
	SA1029 = callCheck("SA1029", "context keys that can collide", contextKey)
	SA1031 = callCheck("SA1031", "encoders whose source is their destination", overlapping)
	SA1032 = callCheck("SA1032", "errors.Is with its arguments swapped", swappedIs)
	SA4027 = newCheck("SA4027", "changes to the copy that URL.Query returns", changedQuery)
	SA4029 = newCheck("SA4029", "slice conversions that are meant to sort", unsorted)
	SA5012 = callCheck("SA5012", "odd numbers of elements where pairs are wanted", oddPairs)
	SA9002 = newCheck("SA9002", "file modes written in decimal", decimalMode)
	SA9005 = callCheck("SA9005", "structs without a field to marshal", nothingToMarshal)
	SA9007 = callCheck("SA9007", "removals of directories that others use", removedDirectory)
)

func headerKeys(pass *analysis.Pass, n ast.Node) {
	file, ok := n.(*ast.File)
	if !ok {
		return
	}

	stored := make(map[ast.Expr]bool)

	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				stored[lhs] = true
				// Reading what the statement stores back is part of storing it.
				for _, rhs := range n.Rhs {
					markSame(stored, rhs, lhs)
				}
			}
		case *ast.IndexExpr:
			t := pass.TypesInfo.TypeOf(n.X)
			if stored[n] || t == nil || !isNamed(t, "net/http", "Header") {
				return true
			}

			if key, ok := stringConstant(pass, n.Index); ok && textproto.CanonicalMIMEHeaderKey(key) != key {
				pass.Reportf(n.Pos(), "keys in http.Header are canonicalized, %q is not canonical; "+
					"fix the constant or use http.CanonicalHeaderKey", key)
			}
		}

		return true
	})
}

// markSame marks the expressions in n that are written as want is.
func markSame(marked map[ast.Expr]bool, n, want ast.Expr) {
	text := types.ExprString(want)

	ast.Inspect(n, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok && types.ExprString(e) == text {
			marked[e] = true
		}

		return true
	})
}

func nilContext(pass *analysis.Pass, call *ast.CallExpr, _ string) {
	sig, ok := pass.TypesInfo.TypeOf(call.Fun).(*types.Signature)
	if !ok || len(call.Args) == 0 || sig.Params().Len() == 0 || !isNamed(sig.Params().At(0).Type(), "context", "Context") {
		return
	}

	if id, ok := ast.Unparen(call.Args[0]).(*ast.Ident); ok && pass.TypesInfo.Uses[id] == types.Universe.Lookup("nil") {
		pass.Reportf(call.Args[0].Pos(), "do not pass a nil Context, even if a function permits it; "+
			"pass context.TODO if you are unsure about which Context to use")
	}
}

func comparedIPs(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	if fn == "bytes.Equal" && isNamed(pass.TypesInfo.TypeOf(call.Args[0]), "net", "IP") &&
		isNamed(pass.TypesInfo.TypeOf(call.Args[1]), "net", "IP") {
		pass.Reportf(call.Pos(), "use net.IP.Equal to compare net.IPs, not bytes.Equal")
	}
}

// writeBuffer returns the parameter of n if it is a Write method of io.Writer
// that keeps the parameter as it got it, else nil.
func writeBuffer(pass *analysis.Pass, n ast.Node) (types.Object, *ast.BlockStmt) {
	fn, ok := n.(*ast.FuncDecl)
	if !ok || fn.Recv == nil || fn.Body == nil || fn.Name.Name != "Write" {
		return nil, nil
	}

	sig, ok := pass.TypesInfo.Defs[fn.Name].Type().(*types.Signature)
	if !ok || sig.Params().Len() != 1 || sig.Results().Len() != 2 ||
		!types.Identical(sig.Params().At(0).Type(), types.NewSlice(types.Typ[types.Byte])) ||
		!types.Identical(sig.Results().At(0).Type(), types.Typ[types.Int]) ||
		!types.Identical(sig.Results().At(1).Type(), types.Universe.Lookup("error").Type()) {
		return nil, nil
	}

	param := sig.Params().At(0)
	if writes(pass, fn.Body, param) > 0 {
		return nil, nil
	}

	return param, fn.Body
}

func changedBuffer(pass *analysis.Pass, n ast.Node) {
	buf, body := writeBuffer(pass, n)
	if buf == nil {
		return
	}

	isBuffer := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)

		return ok && pass.TypesInfo.Uses[id] == buf
	}
	report := func(at ast.Node) {
		pass.Reportf(at.Pos(), "io.Writer.Write must not modify the provided buffer, not even temporarily")
	}
	element := func(e ast.Expr) {
		if index, ok := ast.Unparen(e).(*ast.IndexExpr); ok && isBuffer(index.X) {
			report(e)
		}
	}

	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				element(lhs)
			}
		case *ast.IncDecStmt:
			element(n.X)
		case *ast.CallExpr:
			if typeinfo.IsBuiltin(pass.TypesInfo, n, "append") && isBuffer(n.Args[0]) {
				report(n)
			}
		}

		return true
	})
}

func drainedReset(pass *analysis.Pass, n ast.Node) {
	stmt, ok := n.(*ast.IfStmt)
	if !ok {
		return
	}

	ast.Inspect(stmt.Cond, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || typeinfo.CalleeName(pass.TypesInfo, call) != "(*time.Timer).Reset" {
			return true
		}

		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && receives(stmt.Body, types.ExprString(sel.X)+".C") {
			pass.Reportf(call.Pos(), "it is not possible to use Reset's return value correctly, "+
				"as there is a race condition between draining the channel and the new timer expiring")
		}

		return true
	})
}

func receives(body *ast.BlockStmt, channel string) bool {
	found := false

	ast.Inspect(body, func(n ast.Node) bool {
		if u, ok := n.(*ast.UnaryExpr); ok && u.Op == token.ARROW {
			found = found || types.ExprString(u.X) == channel
		}

		return !found
	})

	return found
}

// marshaled returns the value that a call of fn marshals as format, else nil.
// decodes also takes the calls that unmarshal into it.
func marshaled(call *ast.CallExpr, fn string) (value ast.Expr, format string, decodes bool) {
	for _, format := range []string{"json", "xml"} {
		switch fn {
		case "encoding/" + format + ".Marshal", "encoding/" + format + ".MarshalIndent",
			"(*encoding/" + format + ".Encoder).Encode":
			return call.Args[0], format, false
		case "encoding/" + format + ".Unmarshal":
			return call.Args[1], format, true
		case "(*encoding/" + format + ".Decoder).Decode":
			return call.Args[0], format, true
		}
	}

	return nil, "", false
}

// marshalsItself reports whether t or a pointer to it has a method that the
// format's package calls instead of reading the fields.
func marshalsItself(t types.Type, format string) bool {
	if _, ok := t.Underlying().(*types.Pointer); !ok {
		t = types.NewPointer(t)
	}

	methods := types.NewMethodSet(t)
	upper := strings.ToUpper(format)

	return slices.ContainsFunc([]string{"Marshal" + upper, "Unmarshal" + upper, "MarshalText", "UnmarshalText"},
		func(name string) bool { return methods.Lookup(nil, name) != nil })
}

func unsupportedMarshal(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	value, format, decodes := marshaled(call, fn)
	if value == nil || decodes {
		return
	}

	if bad := unsupported(pass.TypesInfo.TypeOf(value), format, make(map[types.Type]bool)); bad != nil {
		pass.Reportf(value.Pos(), "trying to marshal unsupported type %s",
			types.TypeString(bad, types.RelativeTo(pass.Pkg)))
	}
}

// unsupported returns the channel or function type that marshaling a value of t
// would meet, else nil.
func unsupported(t types.Type, format string, seen map[types.Type]bool) types.Type {
	if seen[t] || marshalsItself(t, format) {
		return nil
	}

	seen[t] = true

	switch u := t.Underlying().(type) {
	case *types.Chan, *types.Signature:
		return t
	case *types.Pointer:
		return unsupported(u.Elem(), format, seen)
	case *types.Slice:
		return unsupported(u.Elem(), format, seen)
	case *types.Array:
		return unsupported(u.Elem(), format, seen)
	case *types.Map:
		return unsupported(u.Elem(), format, seen)
	case *types.Struct:
		for i := range u.NumFields() {
			field := u.Field(i)
			name, options, _ := strings.Cut(reflect.StructTag(u.Tag(i)).Get(format), ",")

			// An omitted field is not marshaled while it is nil.
			if !field.Exported() && !field.Embedded() || name == "-" && options == "" || strings.Contains(options, "omit") {
				continue
			}

			if bad := unsupported(field.Type(), format, seen); bad != nil {
				return bad
			}
		}
	}

	return nil
}

func nothingToMarshal(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	value, format, _ := marshaled(call, fn)
	if value == nil {
		return
	}

	t := pass.TypesInfo.TypeOf(value)
	if ptr, ok := t.Underlying().(*types.Pointer); ok {
		t = ptr.Elem()
	}

	s, ok := t.Underlying().(*types.Struct)
	if !ok || s.NumFields() == 0 || marshalsItself(t, format) {
		return
	}

	// An embedded field may promote exported ones.
	for field := range s.Fields() {
		if field.Exported() || field.Embedded() {
			return
		}
	}

	pass.Reportf(value.Pos(), "struct type '%s' doesn't have any exported fields, nor custom marshaling",
		types.TypeString(t, (*types.Package).Name))
}

func unalignedAtomic(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	name, ok := strings.CutPrefix(fn, "sync/atomic.")
	if !ok || !strings.HasSuffix(name, "Int64") && !strings.HasSuffix(name, "Uint64") ||
		len(call.Args) == 0 || pass.TypesSizes.Sizeof(types.Typ[types.Uintptr]) != 4 {
		return
	}

	address, ok := ast.Unparen(call.Args[0]).(*ast.UnaryExpr)
	if !ok || address.Op != token.AND {
		return
	}

	sel, ok := ast.Unparen(address.X).(*ast.SelectorExpr)
	if !ok {
		return
	}

	selection := pass.TypesInfo.Selections[sel]
	if selection == nil || selection.Kind() != types.FieldVal || len(selection.Index()) != 1 {
		return
	}

	t := selection.Recv()
	if ptr, ok := t.Underlying().(*types.Pointer); ok {
		t = ptr.Elem()
	}

	s, ok := t.Underlying().(*types.Struct)
	if !ok {
		return
	}

	// The offset depends on the fields up to this one.
	fields := slices.Collect(s.Fields())[:selection.Index()[0]+1]
	if slices.ContainsFunc(fields, func(f *types.Var) bool { return !typeinfo.SizeKnown(f.Type()) }) {
		return
	}

	if pass.TypesSizes.Offsetsof(fields)[len(fields)-1]%8 != 0 {
		pass.Reportf(call.Args[0].Pos(), "address of non 64-bit aligned field %s passed to sync/atomic.%s", sel.Sel.Name, name)
	}
}

func contextKey(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	if fn != "context.WithValue" {
		return
	}

	t := types.Default(pass.TypesInfo.TypeOf(call.Args[1]))
	if _, ok := types.Unalias(t).(*types.TypeParam); ok {
		return
	}

	empty, isStruct := types.Unalias(t).(*types.Struct)
	_, basic := types.Unalias(t).(*types.Basic)

	switch {
	case !types.Comparable(t):
		pass.Reportf(call.Args[1].Pos(), "keys must be comparable")
	case basic && t != types.Typ[types.UntypedNil], isStruct && empty.NumFields() == 0:
		pass.Reportf(call.Args[1].Pos(), "should not use built-in type %s as key for value; "+
			"define your own type to avoid collisions", t)
	}
}

func overlapping(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	switch fn {
	case "encoding/hex.Encode", "encoding/ascii85.Encode",
		"(*encoding/base64.Encoding).Encode", "(*encoding/base32.Encoding).Encode":
	default:
		return
	}

	if inert(call.Args[0]) && types.ExprString(call.Args[0]) == types.ExprString(call.Args[1]) {
		pass.Reportf(call.Pos(), "overlapping dst and src")
	}
}

// swappedIs reports errors.Is with another package's sentinel as the error that
// is looked into.
func swappedIs(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	if fn != "errors.Is" {
		return
	}

	first, ok := object(pass, call.Args[0]).(*types.Var)
	if ok && first.Pkg() != pass.Pkg && qualified(pass, call.Args[0]) != "" && qualified(pass, call.Args[1]) == "" {
		pass.Reportf(call.Pos(), "arguments have the wrong order")
	}
}

func changedQuery(pass *analysis.Pass, n ast.Node) {
	stmt, ok := n.(*ast.ExprStmt)
	if !ok {
		return
	}

	call, ok := stmt.X.(*ast.CallExpr)
	if !ok {
		return
	}

	switch typeinfo.CalleeName(pass.TypesInfo, call) {
	case "(net/url.Values).Set", "(net/url.Values).Add", "(net/url.Values).Del":
	default:
		return
	}

	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return
	}

	if of, ok := ast.Unparen(sel.X).(*ast.CallExpr); ok && typeinfo.CalleeName(pass.TypesInfo, of) == "(*net/url.URL).Query" {
		pass.Reportf(call.Pos(), "(*net/url.URL).Query returns a copy of the query, modifying it doesn't change the URL")
	}
}

func unsorted(pass *analysis.Pass, n ast.Node) {
	stmt, ok := n.(*ast.AssignStmt)
	if !ok || stmt.Tok != token.ASSIGN || len(stmt.Lhs) != 1 || len(stmt.Rhs) != 1 {
		return
	}

	conversion, ok := stmt.Rhs[0].(*ast.CallExpr)
	if !ok || len(conversion.Args) != 1 || !pass.TypesInfo.Types[conversion.Fun].IsType() {
		return
	}

	switch qualified(pass, conversion.Fun) {
	case "sort.StringSlice", "sort.IntSlice", "sort.Float64Slice":
	default:
		return
	}

	if inert(stmt.Lhs[0]) && types.ExprString(stmt.Lhs[0]) == types.ExprString(conversion.Args[0]) {
		name := types.ExprString(conversion.Fun)
		pass.Reportf(stmt.Pos(), "%s is a type, not a function, and the conversion does not sort", name)
	}
}

func oddPairs(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	if fn != "strings.NewReplacer" {
		return
	}

	elements := call.Args
	if call.Ellipsis.IsValid() {
		literal, ok := ast.Unparen(call.Args[0]).(*ast.CompositeLit)
		if !ok || slices.ContainsFunc(literal.Elts, isKeyed) {
			return
		}

		elements = literal.Elts
	}

	if len(elements)%2 != 0 {
		pass.Reportf(call.Args[0].Pos(), "strings.NewReplacer takes pairs, but got an odd number of elements")
	}
}

func isKeyed(e ast.Expr) bool {
	_, ok := e.(*ast.KeyValueExpr)

	return ok
}

func decimalMode(pass *analysis.Pass, n ast.Node) {
	lit, ok := n.(*ast.BasicLit)
	if !ok || lit.Kind != token.INT || len(lit.Value) != 3 || lit.Value[0] == '0' ||
		// 420 is 0644.
		lit.Value == "420" || strings.Trim(lit.Value, "01234567") != "" {
		return
	}

	t := pass.TypesInfo.TypeOf(lit)
	if t == nil || !isNamed(t, "io/fs", "FileMode") {
		return
	}

	value, _ := constant.Int64Val(pass.TypesInfo.Types[lit].Value)
	pass.Reportf(lit.Pos(), "file mode '%s' evaluates to 0%s; did you mean '0%s'?",
		lit.Value, strconv.FormatInt(value, 8), lit.Value)
}

// removedDirectory reports os.RemoveAll of a directory that others use.
func removedDirectory(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	if fn != "os.RemoveAll" {
		return
	}

	source := ast.Unparen(call.Args[0])
	if id, ok := source.(*ast.Ident); ok {
		source = onlyValue(pass, id)
	}

	named, ok := source.(*ast.CallExpr)
	if !ok {
		return
	}

	switch dir := typeinfo.CalleeName(pass.TypesInfo, named); dir {
	case "os.TempDir", "os.UserCacheDir", "os.UserConfigDir", "os.UserHomeDir":
		pass.Reportf(call.Pos(), "trying to delete the directory %s returns", dir)
	}
}
