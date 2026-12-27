package staticcheck

import (
	"go/ast"
	"go/token"
	"go/types"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"text/template/parse"
	"time"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
)

// The SA checks of constant arguments that the standard library rejects, or
// that cannot do what they say.
var (
	SA1000 = callCheck("SA1000", "invalid regular expressions", regularExpression)
	SA1001 = callCheck("SA1001", "invalid templates", templateText)
	SA1002 = callCheck("SA1002", "invalid layouts given to time.Parse", timeLayout)
	SA1003 = callCheck("SA1003", "values that encoding/binary cannot serialize", binaryData)
	SA1004 = callCheck("SA1004", "sleeps of a few nanoseconds", shortSleep)
	SA1005 = callCheck("SA1005", "command lines given to exec.Command as a program", commandLine)
	SA1007 = callCheck("SA1007", "invalid URLs given to url.Parse", invalidURL)
	SA1010 = callCheck("SA1010", "FindAll calls that ask for no matches", findNone)
	SA1011 = callCheck("SA1011", "invalid UTF-8 where the strings package wants runes", invalidCutset)
	SA1013 = callCheck("SA1013", "Seek calls with whence as the offset", swappedSeek)
	SA1016 = callCheck("SA1016", "signals that cannot be trapped", untrappable)
	SA1018 = callCheck("SA1018", "Replace calls that replace nothing", replaceNothing)
	SA1020 = callCheck("SA1020", "invalid addresses to listen on", listenAddress)
	SA1024 = callCheck("SA1024", "cutsets with a character twice", duplicateCutset)
	SA1030 = callCheck("SA1030", "invalid arguments to strconv", strconvArguments)
	SA4030 = callCheck("SA4030", "random numbers that are always zero", randomZero)
)

func regularExpression(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	compile := func(expr string) error { _, err := regexp.Compile(expr); return err }

	switch fn {
	case "regexp.Compile", "regexp.MustCompile", "regexp.Match", "regexp.MatchString", "regexp.MatchReader":
	case "regexp.CompilePOSIX", "regexp.MustCompilePOSIX":
		compile = func(expr string) error { _, err := regexp.CompilePOSIX(expr); return err }
	default:
		return
	}

	if expr, ok := stringConstant(pass, call.Args[0]); ok {
		if err := compile(expr); err != nil {
			pass.Reportf(call.Args[0].Pos(), "%s", err)
		}
	}
}

// templateText checks a template parsed where it is made, as what else holds
// its delimiters is not visible.
func templateText(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	if fn != "(*text/template.Template).Parse" && fn != "(*"+htmlTemplate+".Template).Parse" {
		return
	}

	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return
	}

	made, ok := ast.Unparen(sel.X).(*ast.CallExpr)
	if !ok {
		return
	}

	if name := typeinfo.CalleeName(pass.TypesInfo, made); name != "text/template.New" && name != htmlTemplate+".New" {
		return
	}

	text, ok := stringConstant(pass, call.Args[0])
	if !ok {
		return
	}

	// Functions may be added before the template runs, so their names say nothing.
	tree := parse.New("template")
	tree.Mode = parse.SkipFuncCheck

	if _, err := tree.Parse(text, "", "", map[string]*parse.Tree{}); err != nil {
		pass.Reportf(call.Args[0].Pos(), "%s", err)
	}
}

const htmlTemplate = "html/template"

func timeLayout(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	if fn != "time.Parse" {
		return
	}

	layout, ok := stringConstant(pass, call.Args[0])
	if !ok {
		return
	}

	// A layout parses as a value of itself, but for padding and the zone's Z.
	value := strings.NewReplacer("_", " ", "Z", "-").Replace(layout)
	if _, err := time.Parse(value, value); err != nil {
		pass.Reportf(call.Args[0].Pos(), "%s", err)
	}
}

func binaryData(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	name, ok := strings.CutPrefix(fn, "encoding/binary.")
	if !ok || name != "Write" && name != "Read" {
		return
	}

	t := pass.TypesInfo.TypeOf(call.Args[2])
	switch u := types.Unalias(t).Underlying().(type) {
	case *types.Interface:
		return
	case *types.Pointer:
		if s, ok := u.Elem().Underlying().(*types.Slice); ok {
			t = s.Elem()
		} else {
			t = u.Elem()
		}
	case *types.Slice:
		t = u.Elem()
	}

	if !fixedSize(t) {
		pass.Reportf(call.Args[2].Pos(), "value of type %s cannot be used with binary.%s",
			types.TypeString(pass.TypesInfo.TypeOf(call.Args[2]), types.RelativeTo(pass.Pkg)), name)
	}
}

// fixedSize reports whether encoding/binary knows the size of t, or it is a
// type parameter, of which nothing is known.
func fixedSize(t types.Type) bool {
	if _, ok := types.Unalias(t).(*types.TypeParam); ok {
		return true
	}

	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch u.Kind() {
		case types.Int, types.Uint, types.Uintptr, types.String, types.UnsafePointer,
			types.UntypedInt, types.UntypedString, types.UntypedNil:
			return false
		}

		return true
	case *types.Array:
		return fixedSize(u.Elem())
	case *types.Struct:
		for field := range u.Fields() {
			if !fixedSize(field.Type()) {
				return false
			}
		}

		return true
	}

	return false
}

func shortSleep(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	// A longer bare number is likely meant as it is.
	const meant = 120

	if fn != "time.Sleep" {
		return
	}

	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return
	}

	if n, ok := intConstant(pass, lit); ok && n > 0 && n < meant {
		pass.Reportf(lit.Pos(), "sleeping for %d nanoseconds is probably a bug; be explicit if it isn't", n)
	}
}

func commandLine(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	var arg ast.Expr

	switch fn {
	case "os/exec.Command":
		arg = call.Args[0]
	case "os/exec.CommandContext":
		arg = call.Args[1]
	default:
		return
	}

	// A path may hold spaces.
	if name, ok := stringConstant(pass, arg); ok && strings.Contains(name, " ") && !strings.ContainsAny(name, `/\`) {
		pass.Reportf(arg.Pos(), "first argument to exec.Command looks like a shell command, but a program name or path are expected")
	}
}

func invalidURL(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	if fn != "net/url.Parse" {
		return
	}

	if raw, ok := stringConstant(pass, call.Args[0]); ok {
		if _, err := url.Parse(raw); err != nil {
			pass.Reportf(call.Args[0].Pos(), "%q is not a valid URL: %s", raw, err)
		}
	}
}

func findNone(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	if !strings.HasPrefix(fn, "(*regexp.Regexp).FindAll") {
		return
	}

	last := call.Args[len(call.Args)-1]
	if n, ok := intConstant(pass, last); ok && n == 0 {
		pass.Reportf(last.Pos(), "calling the FindAll methods with n == 0 will return no results, did you mean -1?")
	}
}

func invalidCutset(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	switch fn {
	case "strings.ContainsAny", "strings.IndexAny", "strings.LastIndexAny",
		"strings.Trim", "strings.TrimLeft", "strings.TrimRight":
		if s, ok := stringConstant(pass, call.Args[1]); ok && !utf8.ValidString(s) {
			pass.Reportf(call.Args[1].Pos(), "argument is not a valid UTF-8 encoded string")
		}
	}
}

func swappedSeek(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	if !strings.HasSuffix(fn, ").Seek") || len(call.Args) != 2 {
		return
	}

	switch qualified(pass, call.Args[0]) {
	case "io.SeekStart", "io.SeekCurrent", "io.SeekEnd":
		pass.Reportf(call.Args[0].Pos(), "the first argument of io.Seeker is the offset, but an io.Seek* constant is being used instead")
	}
}

func untrappable(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	var signals []ast.Expr

	switch fn {
	case "os/signal.Notify":
		signals = call.Args[1:]
	case "os/signal.Ignore", "os/signal.Reset":
		signals = call.Args
	default:
		return
	}

	for _, s := range signals {
		switch qualified(pass, s) {
		case "os.Kill", "syscall.SIGKILL", "golang.org/x/sys/unix.SIGKILL":
			pass.Reportf(s.Pos(), "SIGKILL cannot be trapped (did you mean syscall.SIGTERM?)")
		case "syscall.SIGSTOP", "golang.org/x/sys/unix.SIGSTOP":
			pass.Reportf(s.Pos(), "SIGSTOP cannot be trapped")
		}
	}
}

func replaceNothing(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	if fn != "strings.Replace" && fn != "bytes.Replace" || len(call.Args) != 4 {
		return
	}

	if n, ok := intConstant(pass, call.Args[3]); ok && n == 0 {
		pass.Reportf(call.Args[3].Pos(), "calling %s with n == 0 will return no results, did you mean -1?", fn)
	}
}

func listenAddress(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	var arg ast.Expr

	switch fn {
	case "net.Listen":
		// Other networks take other addresses.
		network, ok := stringConstant(pass, call.Args[0])
		if !ok || !strings.HasPrefix(network, "tcp") {
			return
		}

		arg = call.Args[1]
	case "net/http.ListenAndServe", "net/http.ListenAndServeTLS":
		arg = call.Args[0]
	default:
		return
	}

	if address, ok := stringConstant(pass, arg); ok && address != "" && !validAddress(address) {
		pass.Reportf(arg.Pos(), "invalid port or service name in host:port pair")
	}
}

var serviceName = regexp.MustCompile(`^[0-9A-Za-z-]*[A-Za-z][0-9A-Za-z-]*$`)

func validAddress(address string) bool {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}

	if n, err := strconv.Atoi(port); err == nil {
		return n >= 0 && n <= 65535
	}

	return port == "" || serviceName.MatchString(port)
}

func duplicateCutset(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	switch fn {
	case "strings.Trim", "strings.TrimLeft", "strings.TrimRight":
	default:
		return
	}

	cutset, ok := stringConstant(pass, call.Args[1])
	if !ok {
		return
	}

	seen := make(map[rune]bool)
	for _, r := range cutset {
		if seen[r] {
			pass.Reportf(call.Args[1].Pos(), "cutset contains duplicate characters")

			return
		}

		seen[r] = true
	}
}

// strconvParameter is what the argument at an index of a strconv function has
// to be.
type strconvParameter struct {
	index int
	valid func(int64) string // what is wrong with the value, else ""
}

func parseBase(n int64) string {
	if n == 0 {
		return ""
	}

	return formatBase(n)
}

func formatBase(n int64) string {
	switch {
	case n < 2:
		return "'base' must not be smaller than 2"
	case n > 36:
		return "'base' must not be larger than 36"
	}

	return ""
}

func intSize(n int64) string {
	if n < 0 || n > 64 {
		return "'bitSize' argument is invalid, must be within 0 and 64"
	}

	return ""
}

func floatSize(n int64) string {
	if n != 32 && n != 64 {
		return "'bitSize' argument is invalid, must be either 32 or 64"
	}

	return ""
}

func complexSize(n int64) string {
	if n != 64 && n != 128 {
		return "'bitSize' argument is invalid, must be either 64 or 128"
	}

	return ""
}

func floatFormat(n int64) string {
	if !strings.ContainsRune("beEfgGxX", rune(n)) {
		return "'fmt' argument is invalid"
	}

	return ""
}

var strconvParameters = map[string][]strconvParameter{
	"ParseComplex":  {{1, complexSize}},
	"ParseFloat":    {{1, floatSize}},
	"ParseInt":      {{1, parseBase}, {2, intSize}},
	"ParseUint":     {{1, parseBase}, {2, intSize}},
	"FormatComplex": {{1, floatFormat}, {3, complexSize}},
	"FormatFloat":   {{1, floatFormat}, {3, floatSize}},
	"FormatInt":     {{1, formatBase}},
	"FormatUint":    {{1, formatBase}},
	"AppendFloat":   {{2, floatFormat}, {4, floatSize}},
	"AppendInt":     {{2, formatBase}},
	"AppendUint":    {{2, formatBase}},
}

func strconvArguments(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	name, ok := strings.CutPrefix(fn, "strconv.")
	if !ok {
		return
	}

	for _, p := range strconvParameters[name] {
		if n, ok := intConstant(pass, call.Args[p.index]); ok && p.valid(n) != "" {
			pass.Reportf(call.Args[p.index].Pos(), "%s", p.valid(n))
		}
	}
}

func randomZero(pass *analysis.Pass, call *ast.CallExpr, fn string) {
	name := fn
	for _, prefix := range []string{"(*math/rand/v2.Rand).", "(*math/rand.Rand).", "math/rand/v2.", "math/rand."} {
		name = strings.TrimPrefix(name, prefix)
	}

	switch name {
	case "Intn", "Int31n", "Int63n", "IntN", "Int32N", "Int64N", "UintN", "Uint32N", "Uint64N", "N":
	default:
		return
	}

	if n, ok := intConstant(pass, call.Args[0]); name != fn && ok && n == 1 {
		pass.Reportf(call.Pos(), "rand.%s(1) is always zero", name)
	}
}
