package errmsgstyle_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/errmsgstyle"
)

func TestAnalyzerUnderStandardDriver(t *testing.T) {
	analysistest.RunWithSuggestedFixes(t, analysistest.TestData(), errmsgstyle.Analyzer, "a")
}
