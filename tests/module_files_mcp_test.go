package tests_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

const multiModuleSource = "package a\n\nimport (\n\t\"example.com/a/sub\"\n\t\"example.com/b\"\n\t\"fmt\"\n\t\"golang.org/x/mod/module\"\n)\n\nvar _ = fmt.Sprint(b.V, sub.V, module.Version{})\n"

func multiModuleFiles(work string) map[string]string {
	return map[string]string{
		"go.work":    work,
		"a/go.mod":   "module example.com/a // the app\n\ngo 1.24\n",
		"a/a.go":     multiModuleSource,
		"a/sub/s.go": "package sub\n\nvar V int\n",
		"b/go.mod":   "module example.com/b\n\ngo 1.24\n",
		"b/b.go":     "package b\n\nvar V int\n",
	}
}

func TestTouch_GroupsImportsOfACommentedWorkspaceModule(t *testing.T) {
	dir := filepath.Join(writeInlineWorkspace(t, multiModuleFiles("go 1.24\n\nuse (\n\t./a\n\t./b // shared\n)\n")), "a")

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	module := callJSON(t, sess, "workspace_status", map[string]any{})["module"]
	if module != "example.com/a" {
		t.Errorf("module = %q", module)
	}

	callJSON(t, sess, "touch", map[string]any{"files": []string{"a.go"}})

	want := "import (\n\t\"fmt\"\n\n\t\"golang.org/x/mod/module\"\n\n\t\"example.com/b\"\n\n\t\"example.com/a/sub\"\n)\n"
	if got := readRel(t, dir, "a.go"); !strings.Contains(got, want) {
		t.Errorf("a.go =\n%s\nwant\n%s", got, want)
	}
}

func TestLoadWorkspace_ReportsAMalformedGoWork(t *testing.T) {
	dir := writeInlineWorkspace(t, multiModuleFiles("go 1.24\n\nuse (\n\t./a\n"))

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, map[string]string{"p/p.go": "package p\n"}))
	defer sess.Close()

	res, text := sdCall(t, sess, "load_workspace", map[string]any{"path": filepath.Join(dir, "a")})
	if !res.IsError || !strings.Contains(text, filepath.Join(dir, "go.work")) {
		t.Errorf("want an error naming go.work, got %v %s", res.IsError, text)
	}
}
