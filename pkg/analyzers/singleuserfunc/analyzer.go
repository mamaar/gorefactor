// Package singleuserfunc finds functions that only one other package uses.
package singleuserfunc

import (
	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/module"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
	"github.com/mamaar/gorefactor/pkg/analyzers/toolcall"
	"github.com/mamaar/gorefactor/pkg/refactor"
)

// Analyzer reports exported functions that one other package uses, their own
// does not, and nothing ties to where they are.
var Analyzer = &analysis.Analyzer{
	Name:     "singleuserfunc",
	Doc:      "detects functions that only one other package uses",
	Requires: []*analysis.Analyzer{module.Analyzer, suppress.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	m := pass.ResultOf[module.Analyzer].(*module.Module)
	if m == nil {
		return nil, nil //nolint:nilnil // an analyzer without a result
	}

	findings, err := m.SoleUsers()
	if err != nil {
		return nil, err
	}

	for _, f := range findings {
		pos, ok := module.Pos(pass, f.File, f.Line, f.Column)
		if ok && !suppress.At(pass, pos) {
			pass.Reportf(pos, "%s", message(f))
		}
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

func message(f refactor.SoleUserFinding) string {
	if f.OnlyTests {
		return "only the tests of package " + f.User + " use " + f.Function + ": move it there"
	}

	uses := "only package " + f.User + " uses " + f.Function + ": move it there "
	if f.NameTaken {
		return uses + "under another name"
	}

	return uses + "with " + toolcall.Format("move_symbol",
		toolcall.Arg{Name: "symbol", Value: f.Function},
		toolcall.Arg{Name: "from_package", Value: f.Package},
		toolcall.Arg{Name: "to_package", Value: f.User},
	)
}
