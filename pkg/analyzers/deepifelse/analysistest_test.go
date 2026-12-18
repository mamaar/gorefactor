package deepifelse_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/deepifelse"
)

func TestAnalyzerUnderStandardDriver(t *testing.T) {
	analysistest.RunWithSuggestedFixes(t, analysistest.TestData(), deepifelse.Analyzer, "a")
}
