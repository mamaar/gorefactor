package gocritic_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/gocritic"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), gocritic.Analyzer, "a", "b")
}

// Done is wg.Add(-1), so the suggestion would call itself.
func TestPackageThatDeclaresTheWrapper(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), gocritic.Analyzer, "sync")
}
