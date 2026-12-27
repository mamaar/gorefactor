package staticcheck_test

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/staticcheck"
	"github.com/mamaar/gorefactor/pkg/refactor"
)

// analyzers.Run has facts about the objects of the workspace only.
func TestDeprecationsUnderAnalyzersRun(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":       "module example.com/p\n\ngo 1.27\n",
		"dep/dep.go":   "// Package dep is.\n//\n// Deprecated: gone.\npackage dep\n\n// Deprecated: no.\nvar Old = 1\n",
		"user/user.go": "package user\n\nimport (\n\t\"io/ioutil\"\n\n\t\"example.com/p/dep\"\n)\n\nvar _, _ = dep.Old, ioutil.Discard\n",
	}

	for name, content := range files {
		err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700)
		if err != nil {
			t.Fatal(err)
		}

		err = os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	engine := refactor.CreateEngineWithConfig(&refactor.EngineConfig{}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	ws, err := engine.LoadWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}

	engine.EnsureTypeCheckedPackage(ws, "")

	rr, err := analyzers.Run(ws, staticcheck.SA1019, "")
	if err != nil {
		t.Fatal(err)
	}

	if len(rr.Diagnostics) != 1 || !strings.Contains(rr.Diagnostics[0].Message, "dep.Old is deprecated") {
		t.Errorf("got %v, want only dep.Old", rr.Diagnostics)
	}
}
