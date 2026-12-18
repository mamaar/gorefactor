package refactor

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDiscoverWorkspaceModules_Syntax(t *testing.T) {
	const modB = "module example.com/b\n"

	for _, tt := range []struct{ name, work, modB string }{
		{"single lines", "go 1.24\nuse ./a\nuse ./b\n", modB},
		{"block", "go 1.24\nuse (\n\t./a\n\t./b\n)\n", modB},
		{"both", "go 1.24\nuse ./a\nuse (\n\t./b\n)\n", modB},
		{"block without a space", "go 1.24\nuse(\n\t./a\n\t./b\n)\n", modB},
		{"comment lines", "go 1.24\n// all\nuse (\n\t// each\n\t./a\n\t./b\n)\n", modB},
		{"comment after a directory", "go 1.24\nuse (\n\t./a\n\t./b // shared\n)\n", modB},
		{"comment after a single line", "go 1.24\nuse ./a\nuse ./b // shared\n", modB},
		{"comment after the parenthesis", "go 1.24\nuse ( // all\n\t./a\n\t./b\n)\n", modB},
		{"quoted directory", "go 1.24\nuse ./a\nuse \"./b\"\n", modB},
		{"comment in go.mod", "go 1.24\nuse ./a\nuse ./b\n", "module example.com/b // shared\n"},
		{"quoted module path", "go 1.24\nuse ./a\nuse ./b\n", "module \"example.com/b\"\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := writeThreadContextWorkspace(t, map[string]string{"go.work": tt.work, "a/go.mod": "module example.com/a\n", "b/go.mod": tt.modB})

			modules, err := DiscoverWorkspaceModules(filepath.Join(root, "a"))
			if err != nil {
				t.Fatal(err)
			}

			if !slices.Equal(modules, []string{"example.com/a", "example.com/b"}) {
				t.Errorf("modules = %q", modules)
			}
		})
	}
}

func TestDiscoverWorkspaceModules_Malformed(t *testing.T) {
	root := writeThreadContextWorkspace(t, map[string]string{"go.work": "go 1.24\nuse (\n\t./a\n"})

	_, err := DiscoverWorkspaceModules(root)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(root, "go.work")) {
		t.Errorf("err = %v, want one naming the go.work file", err)
	}
}

func TestDiscoverWorkspaceModules(t *testing.T) {
	// Set up a temp directory with go.work and two module directories.
	tmpDir := t.TempDir()

	// Create go.work
	goWork := `go 1.21

use (
	./moduleA
	./moduleB
)
`

	err := os.WriteFile(filepath.Join(tmpDir, "go.work"), []byte(goWork), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create moduleA/go.mod
	err = os.MkdirAll(filepath.Join(tmpDir, "moduleA"), 0755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(tmpDir, "moduleA", "go.mod"), []byte("module github.com/test/moduleA\n\ngo 1.21\n"), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create moduleB/go.mod
	err = os.MkdirAll(filepath.Join(tmpDir, "moduleB"), 0755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(tmpDir, "moduleB", "go.mod"), []byte("module github.com/test/moduleB\n\ngo 1.21\n"), 0644)
	if err != nil {
		t.Fatal(err)
	}

	modules, err := DiscoverWorkspaceModules(filepath.Join(tmpDir, "moduleA"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(modules) != 2 {
		t.Fatalf("expected 2 modules, got %d: %v", len(modules), modules)
	}

	found := map[string]bool{}
	for _, m := range modules {
		found[m] = true
	}

	if !found["github.com/test/moduleA"] || !found["github.com/test/moduleB"] {
		t.Errorf("unexpected modules: %v", modules)
	}
}

func TestDiscoverWorkspaceModules_NoGoWork(t *testing.T) {
	tmpDir := t.TempDir()

	modules, err := DiscoverWorkspaceModules(tmpDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if modules != nil {
		t.Errorf("expected nil modules when no go.work, got %v", modules)
	}
}

func TestDiscoverWorkspaceModules_MissingGoMod(t *testing.T) {
	tmpDir := t.TempDir()

	goWork := `go 1.21

use ./nomod
`

	err := os.WriteFile(filepath.Join(tmpDir, "go.work"), []byte(goWork), 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Create directory without go.mod
	err = os.MkdirAll(filepath.Join(tmpDir, "nomod"), 0755)
	if err != nil {
		t.Fatal(err)
	}

	modules, err := DiscoverWorkspaceModules(tmpDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(modules) != 0 {
		t.Errorf("expected 0 modules, got %d: %v", len(modules), modules)
	}
}
