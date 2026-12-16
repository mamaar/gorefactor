package analysis

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func TestModuleFilesChanged(t *testing.T) {
	for _, name := range []string{"m/go.mod", "m/go.sum", "go.work", "go.work.sum"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()

			err := os.Mkdir(filepath.Join(dir, "m"), 0o755)
			if err != nil {
				t.Fatal(err)
			}

			for path, content := range map[string]string{"m/go.mod": "module example.com/m\n", "go.work": "go 1.22\n\nuse ./m\n"} {
				err := os.WriteFile(filepath.Join(dir, path), []byte(content), 0o644)
				if err != nil {
					t.Fatal(err)
				}
			}

			set, err := LoadWorkspaceSet(filepath.Join(dir, "m"), DefaultBuildConfig(), slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}

			if set.ModuleFilesChanged() {
				t.Error("changed before any edit")
			}

			err = os.WriteFile(filepath.Join(dir, name), []byte("// edited\n"), 0o644)
			if err != nil {
				t.Fatal(err)
			}

			if !set.ModuleFilesChanged() {
				t.Error("not changed after the edit")
			}
		})
	}
}
