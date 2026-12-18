package missingctx_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/missingctx"
)

func TestAnalyzerUnderStandardDriver(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), missingctx.Analyzer, "a")
}
