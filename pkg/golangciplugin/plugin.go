// Package golangciplugin registers gorefactor's analyzers as a golangci-lint
// module plugin.
package golangciplugin

import (
	"github.com/golangci/plugin-module-register/register"
	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/all"
)

func init() {
	register.Plugin("gorefactor", func(any) (register.LinterPlugin, error) {
		return plugin{}, nil
	})
}

type plugin struct{}

func (plugin) BuildAnalyzers() ([]*analysis.Analyzer, error) {
	return all.Analyzers, nil
}

func (plugin) GetLoadMode() string {
	return register.LoadModeTypesInfo
}
