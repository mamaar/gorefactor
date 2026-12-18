package nilreceiver_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/nilreceiver"
)

func TestAnalyzerUnderStandardDriver(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), nilreceiver.Analyzer, "a")
}
