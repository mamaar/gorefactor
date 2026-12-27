package suite_test

import (
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/suite"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

func TestNamesAreUniqueAndValid(t *testing.T) {
	err := analysis.Validate(suite.Analyzers)
	if err != nil {
		t.Fatal(err)
	}

	seen := make(map[string]bool)

	for _, a := range suite.Analyzers {
		if seen[a.Name] {
			t.Errorf("two analyzers are named %s", a.Name)
		}

		seen[a.Name] = true

		// A group of several analyzers must not share a name with one of
		// another, or //nolint would be ambiguous.
		if g := suppress.GroupOf(a); g != a.Name && seen[g] {
			t.Errorf("group %s of %s is also an analyzer", g, a.Name)
		}
	}
}
