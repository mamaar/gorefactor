package all_test

import (
	"fmt"
	"go/token"
	"io"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/packages"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/all"
	"github.com/mamaar/gorefactor/pkg/analyzers/module"
	"github.com/mamaar/gorefactor/pkg/refactor"
)

func TestRunnerAndStandardDriverAgreeOnThisRepo(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}

	ours := runnerFindings(t, root)
	standard := standardFindings(t, root)

	if len(standard) == 0 {
		t.Fatal("the standard driver found nothing to compare")
	}

	for _, f := range slices.Sorted(maps.Keys(standard)) {
		if !ours[f] {
			t.Errorf("only the standard driver reports %s", f)
		}
	}

	for _, f := range slices.Sorted(maps.Keys(ours)) {
		if !standard[f] {
			t.Errorf("only our runner reports %s", f)
		}
	}
}

func runnerFindings(t *testing.T, root string) map[string]bool {
	t.Helper()

	engine := refactor.CreateEngineWithConfig(&refactor.EngineConfig{SkipCompilation: true}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	ws, err := engine.LoadWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}

	engine.(*refactor.DefaultEngine).EnsureTypeCheckedPackage(ws, "")

	m := module.Of(engine.(*refactor.DefaultEngine))

	found := make(map[string]bool)

	for _, a := range all.Analyzers {
		rr, err := analyzers.Run(ws, a, "", analyzers.WithModule(m))
		if err != nil {
			t.Fatal(err)
		}

		for _, d := range rr.Diagnostics {
			found[finding(ws.FileSet, a, d)] = true
		}
	}

	return found
}

func standardFindings(t *testing.T, root string) map[string]bool {
	t.Helper()

	pkgs, err := packages.Load(&packages.Config{Mode: packages.LoadSyntax, Dir: root, Tests: true}, "./...")
	if err != nil {
		t.Fatal(err)
	}

	graph, err := checker.Analyze(all.Analyzers, pkgs, nil)
	if err != nil {
		t.Fatal(err)
	}

	found := make(map[string]bool)

	for _, act := range graph.Roots {
		if act.Err != nil {
			t.Fatalf("%v: %v", act, act.Err)
		}

		for _, d := range act.Diagnostics {
			found[finding(act.Package.Fset, act.Analyzer, d)] = true
		}
	}

	return found
}

// finding renders d with its suggested edits.
func finding(fset *token.FileSet, a *analysis.Analyzer, d analysis.Diagnostic) string {
	s := fmt.Sprintf("%s: %s: %s", fset.Position(d.Pos), a.Name, d.Message)

	for _, fix := range d.SuggestedFixes {
		for _, e := range fix.TextEdits {
			start, end := analyzers.EditRange(fset, e)
			s += fmt.Sprintf(" [%d-%d %q]", start.Offset, end.Offset, e.NewText)
		}
	}

	return s
}
