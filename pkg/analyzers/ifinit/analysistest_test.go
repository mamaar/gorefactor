package ifinit_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/ifinit"
)

func TestAnalyzerUnderStandardDriver(t *testing.T) {
	analysistest.RunWithSuggestedFixes(t, analysistest.TestData(), ifinit.Analyzer, "a")
}
