package booleanbranch_test

import (
	"go/ast"
	"go/format"
	"go/importer"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"sort"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/booleanbranch"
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

	info := &gotypes.Info{
		Types: make(map[ast.Expr]gotypes.TypeAndValue),
		Defs:  make(map[*ast.Ident]gotypes.Object),
		Uses:  make(map[*ast.Ident]gotypes.Object),
	}
	conf := gotypes.Config{Importer: importer.Default()}

	typesPkg, err := conf.Check("testpkg", fileSet, []*ast.File{astFile}, info)
	if err != nil {
		t.Fatalf("type check: %v", err)
	}

	pkg.TypesInfo, pkg.TypesPkg = info, typesPkg

	return &types.Workspace{
		Packages: map[string]*types.Package{"test/testpkg": pkg},
		FileSet:  fileSet,
	}
}

func TestBooleanBranch_Violation(t *testing.T) {
	src := `package testpkg

func foo(x string) {
	isA := x == "a"
	isB := x == "b"
	if isA {
		doA()
	} else if isB {
		doB()
	}
}

func doA() {}
func doB() {}
`
	ws := createTestWorkspace(t, src)

	rr, err := analyzers.Run(ws, booleanbranch.Analyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	results, ok := rr.Result.([]*booleanbranch.Result)
	if !ok {
		t.Fatalf("Expected []*booleanbranch.Result, got %T", rr.Result)
	}

	if len(results) != 1 {
		t.Fatalf("Expected 1 violation, got %d", len(results))
	}

	v := results[0]
	if v.Function != "foo" {
		t.Errorf("Expected function 'foo', got %q", v.Function)
	}

	if v.BranchCount < 2 {
		t.Errorf("Expected BranchCount >= 2, got %d", v.BranchCount)
	}

	if v.SourceVariable != "x" {
		t.Errorf("Expected SourceVariable 'x', got %q", v.SourceVariable)
	}
}

func TestBooleanBranch_NoViolationSingleBoolean(t *testing.T) {
	// Only one boolean assignment from the same source — does not meet the
	// minBranches=2 threshold, so no violation should be reported.
	src := `package testpkg

func foo(x string) {
	isA := x == "a"
	if isA {
		doA()
	}
}

func doA() {}
`
	ws := createTestWorkspace(t, src)

	rr, err := analyzers.Run(ws, booleanbranch.Analyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	results, ok := rr.Result.([]*booleanbranch.Result)
	if !ok {
		t.Fatalf("Expected []*booleanbranch.Result, got %T", rr.Result)
	}

	if len(results) != 0 {
		t.Errorf("Expected 0 violations for single boolean branch, got %d", len(results))
	}
}

func TestBooleanBranch_MultipleSources_OnlyGroupedViolation(t *testing.T) {
	// Two boolean vars derived from the same source "x" plus one from a different
	// source "y". Only the "x" group (2 booleans) should be flagged.
	src := `package testpkg

func foo(x, y string) {
	isA := x == "a"
	isB := x == "b"
	isC := y == "c"
	if isA {
		doA()
	} else if isB {
		doB()
	}
	if isC {
		doC()
	}
}

func doA() {}
func doB() {}
func doC() {}
`
	ws := createTestWorkspace(t, src)

	rr, err := analyzers.Run(ws, booleanbranch.Analyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	results, ok := rr.Result.([]*booleanbranch.Result)
	if !ok {
		t.Fatalf("Expected []*booleanbranch.Result, got %T", rr.Result)
	}

	if len(results) != 1 {
		t.Fatalf("Expected 1 violation (only the 'x' group), got %d", len(results))
	}

	if results[0].SourceVariable != "x" {
		t.Errorf("Expected SourceVariable 'x', got %q", results[0].SourceVariable)
	}
}

func TestBooleanBranch_FixesNestedIndependentBranchesAndKeepsDataUse(t *testing.T) {
	src := `package testpkg

func parse(matches []string) bool {
	if len(matches) > 1 {
		isRepeated := matches[1] == "repeated"
		hasPresence := matches[1] == "optional"
		value := "plain"
		if hasPresence {
			value = "optional"
		}
		// repeated values use a collection shape
		if isRepeated {
			value = "repeated"
		}
		println(value)
		return hasPresence
	}
	return false
}
`
	ws := createTestWorkspace(t, src)

	rr, err := analyzers.Run(ws, booleanbranch.Analyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	changes := analyzers.DiagnosticsToChanges(ws.FileSet, rr.Diagnostics)
	if len(changes) != 3 {
		t.Fatalf("expected one removal and two switch replacements, got %d", len(changes))
	}

	sort.Slice(changes, func(i, j int) bool { return changes[i].Start > changes[j].Start })

	fixed := src
	for _, change := range changes {
		fixed = fixed[:change.Start] + change.NewText + fixed[change.End:]
	}

	formatted, err := format.Source([]byte(fixed))
	if err != nil {
		t.Fatalf("fix does not produce valid Go: %v\n%s", err, fixed)
	}

	got := string(formatted)
	if strings.Contains(got, "isRepeated :=") {
		t.Errorf("branch-only boolean was not removed:\n%s", got)
	}

	if !strings.Contains(got, `hasPresence := matches[1] == "optional"`) {
		t.Errorf("boolean used as data should remain:\n%s", got)
	}

	if strings.Count(got, "switch matches[1]") != 2 {
		t.Errorf("expected both independent branches to become switches:\n%s", got)
	}

	if !strings.Contains(got, "\t\t// repeated values use a collection shape") {
		t.Errorf("intervening comment was not preserved:\n%s", got)
	}
}

// fixChanges returns the number of findings in src and the edits fixing them.
func fixChanges(t *testing.T, src string) (int, []types.Change) {
	t.Helper()

	ws := createTestWorkspace(t, "package testpkg\n\n"+src)

	rr, err := analyzers.Run(ws, booleanbranch.Analyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	return len(rr.Result.([]*booleanbranch.Result)), analyzers.DiagnosticsToChanges(ws.FileSet, rr.Diagnostics)
}

func TestBooleanBranch_ReportsButDoesNotRewriteUnsafeChains(t *testing.T) {
	tests := map[string]string{
		"negated comparison": `func f(s string) int {
	notA := s != "a"
	isB := s == "b"
	if isB {
		return 1
	} else if notA {
		return 2
	}
	return 3
}`,
		"break leaves the enclosing loop": `func f(xs []string) (n int) {
	for _, s := range xs {
		stop := s == "stop"
		skip := s == "skip"
		if stop {
			break
		} else if skip {
			continue
		}
		n++
	}
	return n
}`,
		"break in the else branch": `func f(xs []string) (n int) {
	for _, s := range xs {
		isA := s == "a"
		isB := s == "b"
		if isA {
			n++
		} else if isB {
			n--
		} else {
			break
		}
	}
	return n
}`,
		"source reassigned before the chain": `func f(s string) int {
	isA := s == "a"
	isB := s == "b"
	s = "b"
	if isA {
		return 1
	} else if isB {
		return 2
	}
	return len(s)
}`,
		"compared value reassigned before the chain": `func f(s, a, b string) int {
	isA := s == a
	isB := s == b
	a, b = b, a
	if isA {
		return 1
	} else if isB {
		return 2
	}
	return len(a + b)
}`,
		"source changed through a pointer": `func f(s string) int {
	p := &s
	isA := s == "a"
	isB := s == "b"
	*p = "b"
	if isA {
		return 1
	} else if isB {
		return 2
	}
	return 3
}`,
		"field changed by a call": `type T struct{ s string }

func (t *T) reset() { t.s = "b" }

func f(t *T) int {
	isA := t.s == "a"
	isB := t.s == "b"
	t.reset()
	if isA {
		return 1
	} else if isB {
		return 2
	}
	return 3
}`,
		"source changed later in a loop around the chain": `func f(s string) (n int) {
	isA := s == "a"
	isB := s == "b"
	for range 3 {
		if isA {
			n++
		} else if isB {
			n--
		}
		s += "b"
	}
	return n
}`,
		"source changed before a closure runs": `func f(s string) (n int) {
	isA := s == "a"
	isB := s == "b"
	g := func() {
		if isA {
			n++
		} else if isB {
			n--
		}
	}
	s = "b"
	g()
	return n
}`,
		"source shadowed at the chain": `func f(s string) int {
	isA := s == "a"
	isB := s == "b"
	{
		s := "b"
		if isA {
			return 1
		} else if isB {
			return 2
		}
		return len(s)
	}
}`,
		"boolean reassigned before the chain": `func f(s string, force bool) int {
	isA := s == "a"
	isB := s == "b"
	isA = force
	if isA {
		return 1
	} else if isB {
		return 2
	}
	return 3
}`,
		"same constant twice": `const a = "a"

func f(s string) int {
	isA := s == "a"
	alsoA := s == a
	if isA {
		return 1
	} else if alsoA {
		return 2
	}
	return 3
}`,
		"source is a call": `func next() string { return "b" }

func f() int {
	isA := next() == "a"
	isB := next() == "b"
	if isA {
		return 1
	} else if isB {
		return 2
	}
	return 3
}`,
		"compared value is a call": `func next() string { return "b" }

func f(s string) int {
	isA := s == next()
	isB := s == next()
	if isA {
		return 1
	} else if isB {
		return 2
	}
	return 3
}`,
		"constant on the left": `func f(a, b any) int {
	isA := nil == a
	isB := nil == b
	if isA {
		return 1
	} else if isB {
		return 2
	}
	return 3
}`,
		"init statement in the chain": `func g() {}

func f(s string) int {
	isA := s == "a"
	isB := s == "b"
	if g(); isA {
		return 1
	} else if isB {
		return 2
	}
	return 3
}`,
		"chain nested in a chain": `func f(s string) (n int) {
	isA := s == "a"
	isB := s == "b"
	if isA {
		n++
		if isB {
			n--
		}
	}
	return n
}`,
		"raw string in a branch": "func f(s string) string {\n\tisA := s == \"a\"\n\tisB := s == \"b\"\n\tif isA {\n\t\treturn `x\ny`\n\t} else if isB {\n\t\treturn s\n\t}\n\treturn \"\"\n}",
		"comparison shares its line": `func g() {}

func f(s string) int {
	isA := s == "a"; g()
	isB := s == "b"
	if isA {
		return 1
	} else if isB {
		return 2
	}
	return 3
}`,
	}

	for name, src := range tests {
		t.Run(name, func(t *testing.T) {
			findings, changes := fixChanges(t, src)
			if findings != 1 {
				t.Errorf("findings = %d, want 1", findings)
			}

			if len(changes) != 0 {
				t.Errorf("rewrote an unsafe chain: %+v", changes)
			}
		})
	}
}

func TestBooleanBranch_RewritesSafeChains(t *testing.T) {
	tests := map[string]string{
		"source reassigned before the comparisons": `func f(s string) int {
	if s == "" {
		s = "a"
	}
	isA := s == "a"
	isB := s == "b"
	if isA {
		return 1
	} else if isB {
		return 2
	}
	return 3
}`,
		"call between a parameter's comparisons and the chain": `func f(s string) int {
	isA := s == "a"
	isB := s == "b"
	println(s)
	if isA {
		return 1
	} else if isB {
		return 2
	}
	return 3
}`,
		"field compared right before the chain": `type kind string

func f(t *struct{ k kind }) int {
	isA := t.k == kind("a")
	isB := t.k == "b"
	if isA {
		return 1
	} else if isB {
		return 2
	}
	return 3
}`,
		"inside a closure": `func f() func(string) int {
	return func(s string) int {
		isA := s == "a"
		isB := s == "b"
		if isA {
			return 1
		} else if isB {
			return 2
		}
		return 3
	}
}`,
		"break of a loop inside a branch": `func f(s string) (n int) {
	isA := s == "a"
	isB := s == "b"
	if isA {
		for {
			break
		}
	} else if isB {
		n++
	}
	return n
}`,
	}

	for name, src := range tests {
		t.Run(name, func(t *testing.T) {
			_, changes := fixChanges(t, src)
			if len(changes) != 3 {
				t.Errorf("changes = %d, want two removals and one switch", len(changes))
			}
		})
	}
}

func TestBooleanBranch_KeepsAssignmentsToOuterVariables(t *testing.T) {
	_, changes := fixChanges(t, `var isC bool

func f(s string) (ok bool) {
	isA := s == "a"
	isB := s == "b"
	isC = s == "c"
	ok = s == "d"
	if isA {
		println(1)
	} else if isB {
		println(2)
	}
	return
}`)
	if len(changes) != 3 {
		t.Errorf("changes = %d, want only isA and isB removed: %+v", len(changes), changes)
	}
}

func TestBooleanBranch_OverlappingRewritesAreNotBothOffered(t *testing.T) {
	findings, changes := fixChanges(t, `func f(s, u string) (n int) {
	isA := s == "a"
	isB := s == "b"
	isC := u == "c"
	isD := u == "d"
	if isA {
		if isC {
			n++
		} else if isD {
			n--
		}
	} else if isB {
		n = 2
	}
	return n
}`)
	if findings != 2 || len(changes) != 3 {
		t.Errorf("findings = %d, changes = %d; want both reported and only the first rewritten", findings, len(changes))
	}
}
