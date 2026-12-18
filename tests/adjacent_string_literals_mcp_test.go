package tests_test

import (
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestAdjacentStringLiterals_DetectPreviewAndFixOnePackage(t *testing.T) {
	const src = "package p\n\nfunc F(x string) string { return x + \"a\" + `\"b\"` }\n"

	dir := writeInlineWorkspace(t, map[string]string{
		"p/p.go":      src,
		"p/p_test.go": "package p_test\n\nvar _ = \"a\" + \"b\"\n",
		"q/q.go":      "package q\n\nvar _ = \"a\" + \"b\"\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	found := callJSON(t, sess, "detect_adjacent_string_literals", map[string]any{})
	if found["total_count"] != 3.0 {
		t.Errorf("total_count = %v, want 3", found["total_count"])
	}

	preview := callJSON(t, sess, "fix_adjacent_string_literals", map[string]any{"package": "p", "dry_run": true})
	if preview["diffs"] == nil {
		t.Errorf("no diffs in %v", preview)
	}

	assertFileUnchanged(t, dir, "p/p.go", src)

	callJSON(t, sess, "fix_adjacent_string_literals", map[string]any{"package": "p"})
	assertFileContains(t, dir, "p/p.go", "return x + `a\"b\"`")
	assertFileContains(t, dir, "p/p_test.go", "\"ab\"")
	assertFileContains(t, dir, "q/q.go", "\"a\" + \"b\"")
	goVets(t, dir, "")
}
