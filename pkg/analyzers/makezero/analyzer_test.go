package makezero_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/makezero"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), makezero.Analyzer, "a")
}
