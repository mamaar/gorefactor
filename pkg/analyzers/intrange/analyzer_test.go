package intrange_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/intrange"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), intrange.Analyzer, "a")
}
