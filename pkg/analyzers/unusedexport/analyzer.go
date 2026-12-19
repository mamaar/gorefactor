// Package unusedexport finds exported declarations the module does not use.
package unusedexport

import (
	"strings"

	"golang.org/x/tools/go/analysis"

	wsanalysis "github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/analyzers/module"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
	"github.com/mamaar/gorefactor/pkg/analyzers/toolcall"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

// Analyzer reports exported declarations that nothing live in the module uses
// under any build configuration. Uses outside the module are not seen.
var Analyzer = &analysis.Analyzer{
	Name:     "unusedexport",
	Doc:      "detects exported declarations the module does not use",
	Requires: []*analysis.Analyzer{module.Analyzer, suppress.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	m := pass.ResultOf[module.Analyzer].(*module.Module)
	if m == nil {
		return nil, nil //nolint:nilnil // an analyzer without a result
	}

	findings, err := m.UnusedExports()
	if err != nil {
		return nil, err
	}

	for _, f := range findings {
		if f.Cause == wsanalysis.CauseReceiverUnused {
			continue // the type is reported
		}

		pos, ok := module.Pos(pass, f.Symbol.File, f.Symbol.Line, f.Symbol.Column)
		if ok && !suppress.At(pass, pos) {
			name := symbolName(f)
			pass.Reportf(pos, "exported %s %s %s", strings.ToLower(f.Symbol.Kind.String()), name, advice(m, f, name))
		}
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

func symbolName(f refactor.UnusedFinding) string {
	if f.Symbol.Parent == nil {
		return f.Symbol.Name
	}

	return f.Symbol.Parent.Name + "." + f.Symbol.Name
}

func advice(m *module.Module, f refactor.UnusedFinding, name string) string {
	switch f.Cause {
	case wsanalysis.CauseOnlyTests:
		return "is only used by its package's tests: unexport it, or delete it with them"
	case wsanalysis.CauseOnlyUnusedCode:
		return "is only used by unused code: delete them together"
	}

	args := []toolcall.Arg{
		{Name: "symbol", Value: name},
		{Name: "source_file", Value: m.Rel(f.Symbol.File)},
	}
	if f.Symbol.Parent != nil && f.Symbol.Parent.Kind == types.InterfaceSymbol {
		args = append(args, toolcall.Arg{Name: "propagate", Value: true})
	}

	return "is not used in the module: delete it with " + toolcall.Format("safe_delete", args...)
}
