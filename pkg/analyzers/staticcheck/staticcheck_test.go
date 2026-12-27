package staticcheck_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/staticcheck"
)

func TestAnalyzers(t *testing.T) {
	for _, a := range staticcheck.Analyzers {
		t.Run(a.Name, func(t *testing.T) {
			analysistest.Run(t, analysistest.TestData(), a, a.Name)
		})
	}
}

func TestPackageAndItsExternalTestsMayUseWhatItDeprecates(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), staticcheck.SA1019, "own")
}
