package staticcheck_test

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/packages"

	"github.com/mamaar/gorefactor/pkg/analyzers/staticcheck"
)

// count returns what a reports in a module of the Go version.
func count(t *testing.T, a *analysis.Analyzer, version, src, pattern string) int {
	t.Helper()

	dir := t.TempDir()
	for name, content := range map[string]string{"go.mod": "module example.com/p\n\ngo " + version + "\n", "p.go": src} {
		err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	pkgs, err := packages.Load(&packages.Config{Mode: packages.LoadAllSyntax | packages.NeedModule, Dir: dir}, pattern)
	if err != nil {
		t.Fatal(err)
	}

	graph, err := checker.Analyze([]*analysis.Analyzer{a}, pkgs, nil)
	if err != nil {
		t.Fatal(err)
	}

	if graph.Roots[0].Err != nil {
		t.Fatal(graph.Roots[0].Err)
	}

	return len(graph.Roots[0].Diagnostics)
}

func TestReplacementThatTheModuleCannotUseYet(t *testing.T) {
	src := "package p\n\nimport \"io/ioutil\"\n\nvar _ = ioutil.Discard\n"

	// io.Discard and the package's deprecation say "As of Go 1.16".
	for version, want := range map[string]int{"1.15": 0, "1.16": 2} {
		if got := count(t, staticcheck.SA1019, version, src, "."); got != want {
			t.Errorf("go %s: %d findings, want %d", version, got, want)
		}
	}
}

func TestPackageThatDefinesTheReplacement(t *testing.T) {
	// ReplaceAll is Replace with -1.
	if got := count(t, staticcheck.QF1004, "1.27", "package p\n", "strings"); got != 0 {
		t.Errorf("%d findings in strings, want none", got)
	}
}
