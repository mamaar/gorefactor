package mcp

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// A refactoring would leave the code there as it was.
func TestLoadWorkspace_RefusesAFolderThatCannotBeRead(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every folder")
	}

	root := t.TempDir()
	locked := filepath.Join(root, "locked")

	err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/a\n\ngo 1.24\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Mkdir(locked, 0)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	_, err = NewMCPServer(slog.New(slog.NewTextHandler(io.Discard, nil))).LoadWorkspace(root)
	if err == nil {
		t.Error("loaded")
	}
}
