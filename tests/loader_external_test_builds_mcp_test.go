package tests_test

import (
	"path/filepath"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

// A test file the load left out of type-checking that names the changed
// function is listed in skipped_sites, also when it is in a package the change
// edits nothing in.
func TestChangeSignature_ListsLeftOutTestFileOfDependentPackageNamingTheFunction(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"go.mod":      "module example.com/lo\n\ngo 1.22\n",
		"p/p.go":      "package p\n\nfunc Use(c int) {}\n",
		"q/q.go":      "package q\n\nfunc Q() {}\n",
		"q/q_test.go": "package q_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/lo/p\"\n)\n\nfunc TestQ(t *testing.T) {\n\tp.Use(1)\n\tvar _ int = \"x\"\n}\n",
		"r/r_test.go": "package r_test\n\nimport \"testing\"\n\nfunc TestR(t *testing.T) { var _ int = \"y\" }\n",
		"r/r.go":      "package r\n\nfunc R() {}\n",
	})
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)

	defer sess.Close()

	out := changeSigOK(t, sess, map[string]any{
		"function_name": "Use", "source_file": "p/p.go", "subcommand": "add_param", "params": []map[string]any{{"name": "c", "type": "int"}, {"name": "n", "type": "int"}}, "position": 1, "default_value": "0",
	})

	sites, _ := out["skipped_sites"].([]any)

	var listed []string

	for _, s := range sites {
		listed = append(listed, filepath.Base(s.(map[string]any)["file"].(string)))
	}

	if len(listed) != 1 || listed[0] != "q_test.go" {
		t.Errorf("skipped_sites files = %v, want only q_test.go (r_test.go does not name Use)", listed)
	}
}
