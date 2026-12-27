package predeclared_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/predeclared"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), predeclared.Analyzer, "a")
}
