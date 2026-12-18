package golangciplugin

import (
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis"
)

func TestBuildAnalyzers_LeavesOutTheModuleRules(t *testing.T) {
	analyzers, err := plugin{}.BuildAnalyzers()
	if err != nil {
		t.Fatal(err)
	}

	has := func(name string) bool {
		return slices.ContainsFunc(analyzers, func(a *analysis.Analyzer) bool { return a.Name == name })
	}

	if has("unusedexport") || has("unusedparam") || has("singleimpliface") || has("singleuserfunc") || !has("receivername") {
		t.Errorf("got %v", analyzers)
	}
}
