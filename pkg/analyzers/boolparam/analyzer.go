// Package boolparam finds exported functions with bool parameters.
package boolparam

import (
	"fmt"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/signatures"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// Analyzer reports exported functions, outside test files, whose callers pass a
// bool.
var Analyzer = &analysis.Analyzer{
	Name:     "boolparam",
	Doc:      "detects exported functions with bool parameters",
	Requires: []*analysis.Analyzer{suppress.Analyzer, signatures.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	own := pass.ResultOf[signatures.Analyzer].(signatures.Own)

	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.FileStart).Name(), "_test.go") {
			continue
		}

		for _, d := range own[file] {
			bools := boolParams(d.Func.Signature())
			if len(bools) > 0 && d.Exported() && !suppress.At(pass, d.Name.Pos()) {
				pass.ReportRangef(d.Name, "%s takes %s", d, advice(bools))
			}
		}
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// boolParams returns the names of the parameters of type bool itself: a named
// type says at the call what the value means.
func boolParams(signature *types.Signature) []string {
	var names []string

	for v := range signature.Params().Variables() {
		if types.Unalias(v.Type()) == types.Typ[types.Bool] {
			names = append(names, v.Name())
		}
	}

	return names
}

func advice(bools []string) string {
	if len(bools) > 1 {
		return fmt.Sprintf("the bools %s: take an options struct", strings.Join(bools, ", "))
	}

	what := "a bool"
	if bools[0] != "" {
		what = "the bool " + bools[0]
	}

	return what + ": split it in two or take an options struct"
}
