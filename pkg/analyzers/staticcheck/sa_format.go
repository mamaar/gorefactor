package staticcheck

import (
	"go/ast"
	"go/token"
	"go/version"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/typeinfo"
)

// SA1006 reports a format that is not constant and has no arguments, where go
// vet's printf says nothing: in files before Go 1.24.
var SA1006 = newCheck("SA1006", "dynamic formats without arguments", dynamicFormat)

var printfFunctions = func() map[string]bool {
	found := make(map[string]bool)

	for prefix, names := range map[string]string{
		"fmt.":               "Errorf Fprintf Printf Sprintf",
		"log.":               "Fatalf Panicf Printf",
		"(*log.Logger).":     "Fatalf Panicf Printf",
		"(*testing.common).": "Errorf Fatalf Logf Skipf",
		"(testing.TB).":      "Errorf Fatalf Logf Skipf",
	} {
		for name := range strings.FieldsSeq(names) {
			found[prefix+name] = true
		}
	}

	return found
}()

func dynamicFormat(pass *analysis.Pass, n ast.Node) {
	file, ok := n.(*ast.File)
	if !ok {
		return
	}

	v := pass.TypesInfo.FileVersions[file]
	if v == "" || version.Compare(v, "go1.24") >= 0 {
		return
	}

	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || call.Ellipsis != token.NoPos || !printfFunctions[typeinfo.CalleeName(pass.TypesInfo, call)] {
			return true
		}

		format := 0
		if typeinfo.CalleeName(pass.TypesInfo, call) == "fmt.Fprintf" {
			format = 1
		}

		if len(call.Args) == format+1 && pass.TypesInfo.Types[call.Args[format]].Value == nil {
			pass.Reportf(call.Args[format].Pos(), "printf-style function with dynamic format string and no further arguments "+
				"should use print-style function instead")
		}

		return true
	})
}
