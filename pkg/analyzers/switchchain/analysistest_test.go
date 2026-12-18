package switchchain_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/switchchain"
)

func TestAnalyzerUnderStandardDriver(t *testing.T) {
	analysistest.RunWithSuggestedFixes(t, analysistest.TestData(), switchchain.Analyzer, "a")
}
