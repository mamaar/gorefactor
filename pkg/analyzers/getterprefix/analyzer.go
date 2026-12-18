// Package getterprefix finds getters whose name starts with Get.
package getterprefix

import (
	"fmt"
	"go/types"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/signatures"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// Analyzer reports methods GetX without parameters that return a value.
var Analyzer = &analysis.Analyzer{
	Name:     "getterprefix",
	Doc:      "detects getters named GetX instead of X",
	Requires: []*analysis.Analyzer{suppress.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		for _, d := range signatures.Own(pass, file) {
			if d.Owner != nil {
				checkGetter(pass, d)
			}
		}
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

func checkGetter(pass *analysis.Pass, d signatures.Declaration) {
	newName, ok := strings.CutPrefix(d.Name.Name, "Get")

	first, _ := utf8.DecodeRuneInString(newName)
	if !ok || !unicode.IsUpper(first) || suppress.At(pass, d.Name.Pos()) {
		return
	}

	signature := d.Func.Signature()
	if signature.Params().Len() > 0 || signature.Results().Len() == 0 || becomesStandard(newName, signature) {
		return
	}

	taken, _, _ := types.LookupFieldOrMethod(d.Owner, true, pass.Pkg, newName)
	if taken != nil {
		return
	}

	pass.ReportRangef(d.Name, "method %s has a Get prefix: %s", d, renameAdvice(pass.Pkg, d.Owner, d.Name.Name, newName))
}

// renameAdvice holds the rename_method call, unless that tool refuses it: for a
// generic type or one in an external test package.
func renameAdvice(pkg *types.Package, owner *types.Named, oldName, newName string) string {
	if strings.HasSuffix(pkg.Name(), "_test") || owner.TypeParams().Len() > 0 {
		return "rename it to " + newName
	}

	return fmt.Sprintf(`rename it with rename_method {"type_name":%q,"method_name":%q,"new_method_name":%q,"package_path":%q}`,
		owner.Obj().Name(), oldName, newName, pkg.Path())
}

// becomesStandard reports whether a method with this name and signature would
// implement fmt.Stringer or error.
func becomesStandard(name string, signature *types.Signature) bool {
	if name != "String" && name != "Error" {
		return false
	}

	return fmt.Sprint(signature.Results()) == "(string)"
}
