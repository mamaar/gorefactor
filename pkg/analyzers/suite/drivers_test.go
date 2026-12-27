package suite_test

import (
	"cmp"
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
	"github.com/mamaar/gorefactor/pkg/analyzers/module"
	"github.com/mamaar/gorefactor/pkg/analyzers/suite"
	"github.com/mamaar/gorefactor/pkg/refactor"
)

func TestRunnerAndStandardDriverAgreeOnThisRepo(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}

	var ours, standard map[string]bool

	t.Run("drivers", func(t *testing.T) {
		t.Run("ours", func(t *testing.T) {
			t.Parallel()

			ours = runnerFindings(t, root)
		})
		t.Run("standard", func(t *testing.T) {
			t.Parallel()

			standard = standardFindings(t, root)
		})
	})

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

	engine := refactor.CreateEngineWithConfig(&refactor.EngineConfig{}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	ws, err := engine.LoadWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}

	engine.EnsureTypeCheckedPackage(ws, "")

	m := module.Of(engine)

	shared := analyzers.NewShared()
	found := make(map[string]bool)

	for _, a := range suite.WithoutFacts {
		rr, err := analyzers.Run(ws, a, "", analyzers.WithModule(m), analyzers.WithShared(shared))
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

	graph, err := checker.Analyze(suite.WithoutFacts, pkgs, nil)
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

// finding renders d with its suggested edits, sorted by where they apply.
func finding(fset *token.FileSet, a *analysis.Analyzer, d analysis.Diagnostic) string {
	s := fmt.Sprintf("%s: %s: %s", fset.Position(d.Pos), a.Name, d.Message)

	for _, fix := range d.SuggestedFixes {
		edits := slices.Clone(fix.TextEdits)
		slices.SortStableFunc(edits, func(a, b analysis.TextEdit) int { return cmp.Compare(a.Pos, b.Pos) })

		for _, e := range edits {
			start, end := analyzers.EditRange(fset, e)
			s += fmt.Sprintf(" [%d-%d %q]", start.Offset, end.Offset, e.NewText)
		}
	}

	return s
}
