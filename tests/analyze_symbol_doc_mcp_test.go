package tests_test

import "testing"

func TestAnalyzeSymbol_ReturnsTheDocComment(t *testing.T) {
	source := `package a

// T holds.
type T struct{}

// M does.
func (t *T) M() {}

// Grouped.
const (
	// One is the first.
	One = 1
	Two = 2
)

type I interface {
	// Do it.
	Do()
}

func bare() {}
`
	for symbol, want := range map[string]any{
		"T": "T holds.\n", "T.M": "M does.\n", "One": "One is the first.\n", "Two": "Grouped.\n", "bare": nil,
	} {
		out, errMsg := analyzeSymbolIn(t, map[string]string{"a/a.go": source}, map[string]any{"symbol": symbol, "package": "a"})
		if errMsg != "" {
			t.Errorf("%s: %s", symbol, errMsg)
			continue
		}

		if out["doc"] != want {
			t.Errorf("%s: doc = %q, want %q", symbol, out["doc"], want)
		}
	}
}
