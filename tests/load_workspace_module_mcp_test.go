package tests_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestLoadWorkspace_RefusesADirectoryThatIsNoModuleRoot(t *testing.T) {
	loaded := writeInlineWorkspace(t, map[string]string{"p/p.go": "package p\n"})

	repo := writeInlineWorkspace(t, map[string]string{
		"src/go.mod":              "module example.com/app\n\ngo 1.21\n",
		"src/p/p.go":              "package p\n",
		"tools/go.mod":            "module example.com/tools\n\ngo 1.21\n",
		"src/testdata/fix/go.mod": "module example.com/fix\n",
		"go.work":                 "go 1.21\n\nuse ./src\n",
	})

	bare := writeInlineWorkspace(t, map[string]string{"x.go": "package x\n"})

	for _, dir := range []string{repo, bare} {
		err := os.Remove(filepath.Join(dir, "go.mod"))
		if err != nil {
			t.Fatal(err)
		}
	}

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), loaded)
	defer sess.Close()

	for _, tc := range []struct{ path, want string }{
		{repo, filepath.Join(repo, "src") + ", " + filepath.Join(repo, "tools")},
		{filepath.Join(repo, "src", "p"), "inside the module at " + filepath.Join(repo, "src")},
		{bare, bare + " has no go.mod"},
		{filepath.Join(bare, "missing"), "no such file"},
	} {
		res, text := sdCall(t, sess, "load_workspace", map[string]any{"path": tc.path})
		if !res.IsError || !strings.Contains(text, tc.want) || strings.Contains(text, "testdata") {
			t.Errorf("load %s: want an error with %q, got %v %s", tc.path, tc.want, res.IsError, text)
		}
	}

	root := callJSON(t, sess, "workspace_status", map[string]any{})["root_path"]
	if root != loaded {
		t.Errorf("root_path = %v, want the workspace loaded before, %s", root, loaded)
	}
}
