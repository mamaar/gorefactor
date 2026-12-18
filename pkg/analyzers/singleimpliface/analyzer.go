// Package singleimpliface finds interfaces declared beside their only
// implementation.
package singleimpliface

import (
	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/module"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
	"github.com/mamaar/gorefactor/pkg/analyzers/toolcall"
	"github.com/mamaar/gorefactor/pkg/refactor"
)

// Analyzer reports interfaces with one implementation in the module, test files
// included, when both are in the same package.
var Analyzer = &analysis.Analyzer{
	Name:     "singleimpliface",
	Doc:      "detects interfaces declared beside their only implementation",
	Requires: []*analysis.Analyzer{module.Analyzer, suppress.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	m := pass.ResultOf[module.Analyzer].(*module.Module)
	if m == nil {
		return nil, nil //nolint:nilnil // an analyzer without a result
	}

	findings, err := m.SoleImplementations()
	if err != nil {
		return nil, err
	}

	for _, f := range findings {
		pos, ok := module.Pos(pass, f.File, f.Line, f.Column)
		if ok && !suppress.At(pass, pos) {
			pass.Reportf(pos, "interface %s has one implementation, %s, declared beside it: %s", f.Interface, f.Implementation, advice(f))
		}
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

func advice(f refactor.SoleImplementationFinding) string {
	if !f.Movable {
		return "use " + f.Implementation + ", or declare the interface where it is consumed"
	}

	return "move it to its consumer with " + toolcall.Format("move_symbol",
		toolcall.Arg{Name: "symbol", Value: f.Interface},
		toolcall.Arg{Name: "from_package", Value: f.Package},
		toolcall.Arg{Name: "to_package", Value: f.Consumers[0]},
	)
}
