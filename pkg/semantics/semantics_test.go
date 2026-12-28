package semantics

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// load returns the program of a module example.com/w made of files.
func load(t *testing.T, files map[string]string) *Program {
	t.Helper()
	return program(t, loadView(t, files), false)
}

func TestLoad_KeepsTheProgramUntilASourceChanges(t *testing.T) {
	v := loadView(t, map[string]string{"a/a.go": "package a\n\nfunc F() {}\n"})
	first := program(t, v, false)

	v.InvalidateReferenceIndex()

	if program(t, v, false) != first {
		t.Error("the program is built again though no source changed")
	}

	if program(t, v, true) == first {
		t.Error("the program with tests is the one without")
	}

	v.InvalidateDerived()

	if program(t, v, false) == first {
		t.Error("the program is kept though a source changed")
	}
}

func program(t *testing.T, v *analysis.View, includeTests bool) *Program {
	t.Helper()

	p, err := Load(t.Context(), v, includeTests)
	if err != nil {
		t.Fatal(err)
	}

	return p
}

func loadView(t *testing.T, files map[string]string) *analysis.View {
	t.Helper()
	root := t.TempDir()

	files["go.mod"] = "module example.com/w\n\ngo 1.24\n"
	for name, content := range files {
		path := filepath.Join(root, name)

		err := os.MkdirAll(filepath.Dir(path), 0o755)
		if err != nil {
			t.Fatal(err)
		}

		err = os.WriteFile(path, []byte(content), 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}

	set, err := analysis.LoadWorkspaceSet(root, analysis.DefaultBuildConfig(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	return set.Primary()
}
