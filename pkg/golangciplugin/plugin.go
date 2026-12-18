// Package golangciplugin registers gorefactor's analyzers as a golangci-lint
// module plugin.
package golangciplugin

import (
	"slices"

	"github.com/golangci/plugin-module-register/register"
	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/all"
	"github.com/mamaar/gorefactor/pkg/analyzers/module"
)

func init() {
	register.Plugin("gorefactor", func(any) (register.LinterPlugin, error) {
		return plugin{}, nil
	})
}

type plugin struct{}

// BuildAnalyzers leaves out the analyzers that look at the whole module:
// golangci-lint caches the findings of a package until it or a dependency
// changes, not when an importer does.
func (plugin) BuildAnalyzers() ([]*analysis.Analyzer, error) {
	return slices.DeleteFunc(slices.Clone(all.Analyzers), func(a *analysis.Analyzer) bool {
		return slices.Contains(a.Requires, module.Analyzer)
	}), nil
}

func (plugin) GetLoadMode() string {
	return register.LoadModeTypesInfo
}
