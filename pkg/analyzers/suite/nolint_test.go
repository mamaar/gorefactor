package suite_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/packages"

	"github.com/mamaar/gorefactor/pkg/analyzers/suite"
)

// reports returns the "line: message" findings of the named analyzer in the
// file p.go of a module.
func reports(t *testing.T, analyzer string, files map[string]string) []string {
	t.Helper()

	dir := t.TempDir()
	for name, content := range files {
		err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	pkgs, err := packages.Load(&packages.Config{Mode: packages.LoadAllSyntax | packages.NeedModule, Dir: dir, Tests: true}, "./...")
	if err != nil {
		t.Fatal(err)
	}

	i := slices.IndexFunc(suite.Analyzers, func(a *analysis.Analyzer) bool { return a.Name == analyzer })

	graph, err := checker.Analyze(suite.Analyzers[i:i+1], pkgs, nil)
	if err != nil {
		t.Fatal(err)
	}

	var found []string

	for _, act := range graph.Roots {
		if act.Err != nil {
			t.Fatalf("%v: %v", act, act.Err)
		}

		for _, d := range act.Diagnostics {
			found = append(found, d.Message)
		}
	}

	return found
}

const goMod = "module example.com/p\n\ngo 1.27\n"

func TestNolintlintJudgesOurOwnAnalyzers(t *testing.T) {
	tests := map[string]struct {
		src  string
		want int
	}{
		"earlyreturn without a finding":  {"func f(a bool) {\n\tif a { //nolint:earlyreturn\n\t\tprintln()\n\t}\n}", 1},
		"earlyreturn with one":           {"func f(a bool) {\n\tif a { //nolint:earlyreturn\n\t\tprintln(1)\n\t\tprintln(2)\n\t\tprintln(3)\n\t}\n}", 0},
		"receivername without a finding": {"type T int\n\nfunc (t T) a() {}\n\nfunc (t T) b() {} //nolint:receivername", 1},
		"receivername with one":          {"type T int\n\nfunc (t T) a() {}\n\nfunc (t T) b() {}\n\nfunc (x T) c() {} //nolint:receivername", 0},
		"writeonly without a finding":    {"func f() {\n\tn := 0 //nolint:writeonly\n\tprintln(n)\n}", 1},
		"writeonly with one":             {"func f() {\n\tn := 0 //nolint:writeonly\n\tn++\n}", 0},
		"gorefactor without a finding":   {"func f() {} //nolint:gorefactor", 1},
		"gorefactor with one":            {"func f() (*int, error) { return nil, nil } //nolint:gorefactor", 0},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := reports(t, "nolintlint", map[string]string{"go.mod": goMod, "p.go": "package p\n\n" + tt.src + "\n"})
			if len(got) != tt.want {
				t.Errorf("got %q, want %d findings", got, tt.want)
			}
		})
	}
}

func TestNolintGorefactorLeavesVetFindings(t *testing.T) {
	got := reports(t, "assign", map[string]string{"go.mod": goMod, "p.go": "package p\n\nfunc f(x int) { x = x } //nolint:gorefactor\n"})
	if len(got) != 1 {
		t.Errorf("got %q, want the self-assignment", got)
	}
}

func TestLoopclosureCoversOldGoVersions(t *testing.T) {
	src := "package p\n\nfunc F(xs []int) {\n\tfor _, x := range xs {\n\t\tgo func() { println(x) }()\n\t}\n}\n"

	got := reports(t, "loopclosure", map[string]string{"go.mod": "module example.com/p\n\ngo 1.21\n", "p.go": src})
	if len(got) != 1 {
		t.Errorf("got %q, want the captured variable", got)
	}
}
