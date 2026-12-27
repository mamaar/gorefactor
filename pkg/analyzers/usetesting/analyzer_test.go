package usetesting_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/usetesting"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), usetesting.Analyzer, "a")
}
