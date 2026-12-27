package staticcheck_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/staticcheck"
)

func TestAnalyzers(t *testing.T) {
	for _, a := range staticcheck.Analyzers {
		t.Run(a.Name, func(t *testing.T) {
			// Only 32-bit targets leave 64-bit words unaligned.
			if a == staticcheck.SA1027 {
				t.Setenv("GOARCH", "386")
			}

			analysistest.Run(t, analysistest.TestData(), a, a.Name)
		})
	}
}

func TestPackageAndItsExternalTestsMayUseWhatItDeprecates(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), staticcheck.SA1019, "own")
}

func TestJSONsOwnPackageMayTryAnyTag(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), staticcheck.SA5008, "encoding/json/own")
}

// A call may take another's results, or its receiver as an argument.
func TestCallsWhoseArgumentsAreNotTheParameters(t *testing.T) {
	for _, a := range staticcheck.Analyzers {
		t.Run(a.Name, func(t *testing.T) {
			analysistest.Run(t, analysistest.TestData(), a, "shapes")
		})
	}
}
