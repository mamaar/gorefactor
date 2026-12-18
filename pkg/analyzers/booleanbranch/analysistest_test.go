package booleanbranch_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/booleanbranch"
)

func TestAnalyzerUnderStandardDriver(t *testing.T) {
	analysistest.RunWithSuggestedFixes(t, analysistest.TestData(), booleanbranch.Analyzer, "a")
}
