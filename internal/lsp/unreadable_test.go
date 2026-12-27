package lsp

import (
	"os"
	"path/filepath"
	"testing"
)

// lock takes away all access to dir for the rest of the test.
func lock(t *testing.T, dir string) {
	t.Helper()

	if os.Getuid() == 0 {
		t.Skip("root reads every folder")
	}

	err := os.Chmod(dir, 0)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
}

func TestServe_PassesOverAFolderThatCannotBeRead(t *testing.T) {
	root, path := used(t)

	err := os.Mkdir(filepath.Join(root, "locked"), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	lock(t, filepath.Join(root, "locked"))

	c := connect(t)
	c.start(t, root)
	c.eventuallyUses(t, path, 2)

	// Watching the other folders goes on as well.
	err = os.WriteFile(filepath.Join(root, "sub/x/v.go"), []byte("package x\n\nimport \"example.com/m\"\n\nvar _ = a.F\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	c.eventuallyUses(t, path, 3)
}
