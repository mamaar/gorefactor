package resultcount_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/resultcount"
)

func TestAnalyzerUnderStandardDriver(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), resultcount.Analyzer, "a")
}

func TestMaxFlagSetsTheThreshold(t *testing.T) {
	a := resultcount.NewAnalyzer(resultcount.DefaultMax)

	err := a.Flags.Set("max", "1")
	if err != nil {
		t.Fatal(err)
	}

	analysistest.Run(t, analysistest.TestData(), a, "low")
}
