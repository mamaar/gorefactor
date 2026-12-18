package complexity_test

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/complexity"
	"github.com/mamaar/gorefactor/pkg/types"
)

func createTestWorkspace(t *testing.T, src string) *types.Workspace {
	t.Helper()

	fileSet := token.NewFileSet()

	astFile, err := parser.ParseFile(fileSet, "testpkg.go", src, parser.ParseComments)
	if err != nil {
		t.Fatalf("Failed to parse test source: %v", err)
	}

	file := &types.File{
		Path:            "testpkg.go",
		AST:             astFile,
		OriginalContent: []byte(src),
	}

	pkg := &types.Package{
		Name:  "testpkg",
		Path:  "test/testpkg",
		Files: map[string]*types.File{"testpkg.go": file},
	}
	file.Package = pkg

	return &types.Workspace{
		Packages: map[string]*types.Package{"test/testpkg": pkg},
		FileSet:  fileSet,
	}
}

func TestComplexity_SimpleFunction_BelowThreshold(t *testing.T) {
	src := `package testpkg

func simple() int {
	return 42
}
`
	ws := createTestWorkspace(t, src)

	rr, err := analyzers.Run(ws, complexity.Analyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	results, ok := rr.Result.([]*complexity.Result)
	if !ok {
		t.Fatalf("Expected []*complexity.Result, got %T", rr.Result)
	}

	if len(results) != 0 {
		t.Errorf("Expected 0 violations for a simple function, got %d", len(results))
	}
}

func TestComplexity_ComplexFunction_AboveThreshold(t *testing.T) {
	// This function has many branches: 1 base + 10 if/else pairs = cyclomatic >= 10.
	src := `package testpkg

func complex(a, b, c, d, e int) int {
	result := 0
	if a > 0 {
		result++
	}
	if b > 0 {
		result++
	}
	if c > 0 {
		result++
	}
	if d > 0 {
		result++
	}
	if e > 0 {
		result++
	}
	if a > b {
		result++
	}
	if b > c {
		result++
	}
	if c > d {
		result++
	}
	if d > e {
		result++
	}
	if a+b > c+d {
		result++
	}
	return result
}
`
	ws := createTestWorkspace(t, src)

	rr, err := analyzers.Run(ws, complexity.Analyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	results, ok := rr.Result.([]*complexity.Result)
	if !ok {
		t.Fatalf("Expected []*complexity.Result, got %T", rr.Result)
	}

	if len(results) != 1 {
		t.Fatalf("Expected 1 violation for complex function, got %d", len(results))
	}

	v := results[0]
	if v.Function != "complex" {
		t.Errorf("Expected function 'complex', got %q", v.Function)
	}

	if v.CyclomaticComplexity < 10 {
		t.Errorf("Expected CyclomaticComplexity >= 10, got %d", v.CyclomaticComplexity)
	}

	if v.Level == "" {
		t.Error("Expected a non-empty Level string")
	}
}

func TestComplexity_CustomThreshold(t *testing.T) {
	// A function with 3 if-statements has cyclomatic complexity of 4 (1 base + 3).
	// With minComplexity=3 it should be reported; with default (10) it should not.
	src := `package testpkg

func medium(a, b, c int) int {
	result := 0
	if a > 0 {
		result++
	}
	if b > 0 {
		result++
	}
	if c > 0 {
		result++
	}
	return result
}
`
	ws := createTestWorkspace(t, src)

	// Default analyzer (threshold=10) — no result expected.
	rr, err := analyzers.Run(ws, complexity.Analyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	defaultResults, ok := rr.Result.([]*complexity.Result)
	if !ok {
		t.Fatalf("Expected []*complexity.Result, got %T", rr.Result)
	}

	if len(defaultResults) != 0 {
		t.Errorf("Expected 0 results at default threshold, got %d", len(defaultResults))
	}

	// Low-threshold analyzer — should detect the function.
	lowAnalyzer := complexity.NewAnalyzer(complexity.WithMinComplexity(3))

	rr2, err := analyzers.Run(ws, lowAnalyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	lowResults, ok := rr2.Result.([]*complexity.Result)
	if !ok {
		t.Fatalf("Expected []*complexity.Result, got %T", rr2.Result)
	}

	if len(lowResults) != 1 {
		t.Fatalf("Expected 1 result at threshold=3, got %d", len(lowResults))
	}

	if lowResults[0].Function != "medium" {
		t.Errorf("Expected function 'medium', got %q", lowResults[0].Function)
	}
}

func TestComplexity_Metrics(t *testing.T) {
	for _, tt := range []struct {
		name, params, body             string
		cyclomatic, cognitive, nesting int
	}{
		{"nothing", "", "", 1, 0, 0},
		{"if", "a bool", "if a { }", 2, 1, 1},
		{"if else", "a bool", "if a { } else { }", 2, 2, 1},
		{"else if", "a, b bool", "if a { } else if b { } else { }", 3, 3, 1},
		{"nested if", "a, b bool", "if a { if b { } }", 3, 3, 2},
		{"nested in else", "a, b bool", "if a { } else { if b { } }", 3, 4, 2},
		{"like operators", "a, b, c bool", "_ = a && b && c", 3, 1, 0},
		{"mixed operators", "a, b, c, d bool", "if a && b || c && d { }", 5, 4, 1},
		{"operators in a call", "a, b bool", "println(a || b)", 2, 1, 0},
		{"loops", "n []int", "for range n { for i := 0; i < 2 || i > 4; i++ { } }", 4, 4, 2},
		{"switch", "n int", "switch n { case 1, 2: case 3: default: }", 3, 1, 1},
		{"switch without default", "n int", "switch n { case 1: if n > 0 { } }", 3, 3, 2},
		{"type switch", "v any", "switch v.(type) { case int: case string: }", 3, 1, 1},
		{"select", "c chan int", "select { case <-c: default: }", 2, 1, 1},
		{"closure", "a, b bool", "f := func() { if a { }; if b { } }; f()", 3, 4, 2},
		{"returned closure", "a bool", "_ = func() func() { return func() { if a { } } }", 2, 3, 3},
		{"go and defer", "a bool", "go func() { if a { } }(); defer println(a)", 2, 2, 2},
		{"labeled jump", "", "l: for { for { continue l }; break }", 3, 4, 2},
		{"structures in a closure", "n []int, v any, c chan int", "_ = func() { for range n { }; switch { }; switch v.(type) { }; select { } }", 2, 8, 2},
		{"operators in headers", "a, b bool, n []int, v any", "for range n[f2(a || b)] { }; for x := a && b; x; x = a || b { }; switch x := a && b; x || b { }; " +
			"switch x := a && b; y := any(x || b).(type) { }", 10, 11, 1},
		{"closure in a condition", "a, b bool", "_ = a && func() bool { if b { }; return b }()", 3, 3, 2},
		{"case expressions", "a, b bool, c chan bool", "switch { case a && b: }; select { case c <- a || b: }", 5, 4, 1},
		{"plain jump", "", "for { break }", 2, 1, 1},
		{"init statement", "a, b bool", "if c := a && b; c { }", 3, 2, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src := "package testpkg\n\nfunc f(" + tt.params + ") {\n" + tt.body + "\n}\n"

			rr, err := analyzers.Run(createTestWorkspace(t, src), complexity.NewAnalyzer(complexity.WithMinComplexity(1)), "")
			if err != nil {
				t.Fatal(err)
			}

			r := rr.Result.([]*complexity.Result)[0]
			if r.CyclomaticComplexity != tt.cyclomatic || r.CognitiveComplexity != tt.cognitive || r.MaxNestingDepth != tt.nesting {
				t.Errorf("cyclomatic %d, cognitive %d, nesting %d; want %d, %d, %d",
					r.CyclomaticComplexity, r.CognitiveComplexity, r.MaxNestingDepth, tt.cyclomatic, tt.cognitive, tt.nesting)
			}
		})
	}
}

func TestComplexity_LevelsAndSize(t *testing.T) {
	for ifs, want := range map[int]string{0: "low", 3: "low", 4: "moderate", 8: "moderate", 9: "high", 13: "high", 14: "very_high", 18: "very_high", 19: "extreme"} {
		src := "package testpkg\n\nfunc f(a, b bool, _ int) {\n" + strings.Repeat("if a { }\n", ifs) + "}\n\nfunc g(int, string) {}\n"

		rr, err := analyzers.Run(createTestWorkspace(t, src), complexity.NewAnalyzer(complexity.WithMinComplexity(0)), "")
		if err != nil {
			t.Fatal(err)
		}

		for _, r := range rr.Result.([]*complexity.Result) {
			switch {
			case r.Function == "f" && (r.Level != want || r.LinesOfCode != ifs+2 || r.Parameters != 3):
				t.Errorf("%d ifs: level %s, %d lines, %d parameters; want %s, %d, 3", ifs, r.Level, r.LinesOfCode, r.Parameters, want, ifs+2)
			case r.Function == "g" && r.Parameters != 2:
				t.Errorf("g has %d parameters, want 2", r.Parameters)
			}
		}
	}
}
