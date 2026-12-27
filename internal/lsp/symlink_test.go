package lsp

import (
	"os"
	"path/filepath"
	"testing"
)

func TestServe_ARootThatIsASymlinkIsSearchedAsSpelled(t *testing.T) {
	target, _ := used(t)
	root := filepath.Join(t.TempDir(), "link")

	err := os.Symlink(target, root)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(root, "a.go")
	c := connect(t)
	c.start(t, root)
	c.eventuallyUses(t, path, 2)

	got := decoded(t, c.ask(t, "textDocument/references", at(path, 2, 5)))
	if want := uriOf(filepath.Join(root, "sub/x/u.go")); got[1].URI != want {
		t.Errorf("use in %s, want %s", got[1].URI, want)
	}

	// Changes are noticed too.
	err = os.WriteFile(filepath.Join(root, "sub/x/v.go"), []byte("package x\n\nimport \"example.com/m\"\n\nvar _ = a.F\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	c.eventuallyUses(t, path, 3)
}
