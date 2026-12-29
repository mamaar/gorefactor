package errorlint_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/mamaar/gorefactor/pkg/analyzers/errorlint"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), errorlint.Analyzer, "a")
}

func TestSuggestedFixes(t *testing.T) {
	results := analysistest.RunWithSuggestedFixes(t, analysistest.TestData(), errorlint.Analyzer, "fix", "shadow")

	// analysistest does not compare a golden file that no fix touches.
	fixed := make(map[string]bool)

	for _, r := range results {
		for _, d := range r.Action.Diagnostics {
			if len(d.SuggestedFixes) > 0 {
				fixed[r.Action.Package.Fset.Position(d.Pos).Filename+".golden"] = true
			}
		}
	}

	goldens, err := filepath.Glob(filepath.Join(analysistest.TestData(), "src", "*", "*.golden"))
	if err != nil {
		t.Fatal(err)
	}

	for _, golden := range goldens {
		if !fixed[golden] {
			t.Errorf("no fix in the source of %s", golden)
		}

		delete(fixed, golden)
	}

	for golden := range fixed {
		t.Errorf("fixes without %s", golden)
	}
}
