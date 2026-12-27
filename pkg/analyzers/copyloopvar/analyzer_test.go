package copyloopvar_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/copyloopvar"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), copyloopvar.Analyzer, "a")
}
