package complexity_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/complexity"
)

func TestAnalyzerUnderStandardDriver(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), complexity.Analyzer, "a")
}
