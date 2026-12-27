package thelper_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/thelper"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), thelper.Analyzer, "a")
}
