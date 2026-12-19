package tests_test

import (
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestWriteOnlyLocals_DetectPreviewAndFixKeepsPackageVetting(t *testing.T) {
	const src = `package p

import (
	"net/http"
	"strings"
)

func Count(items []string) int {
	total := 0
	skipped := make(map[string]int)
	status := http.StatusOK
	for range items {
		total++
		skipped["x"]++
		status++
	}

	names := []string{}
	names = append(names, strings.ToUpper("a"))

	return total
}

func Pair() int {
	n, err := atoi("1")
	n++
	if err != nil {
		return 0
	}

	return 1
}

func atoi(string) (int, error) { return 0, nil }
`

	const untouched = "package q\n\nfunc F(d int) int {\n\tn := 1\n\tn /= d\n\n\tr := 0\n\tfor _, k := range []int{1} {\n\t\tr += k\n\t}\n\n\treturn 0\n}\n"

	dir := writeInlineWorkspace(t, map[string]string{"p/p.go": src, "q/q.go": untouched})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	found := callJSON(t, sess, "detect_write_only_locals", map[string]any{})
	if found["total_count"] != 6.0 {
		t.Errorf("total_count = %v, want 6 in %v", found["total_count"], found)
	}

	preview := callJSON(t, sess, "fix_write_only_locals", map[string]any{"dry_run": true})
	if preview["diffs"] == nil || preview["blocking_issue"] != nil {
		t.Errorf("dry run = %v", preview)
	}

	assertFileUnchanged(t, dir, "p/p.go", src)

	out := callJSON(t, sess, "fix_write_only_locals", map[string]any{})
	if out["skipped_count"] != 3.0 {
		t.Errorf("skipped_count = %v, want 3 (names, n /= d, r and its range variable) in %v", out["skipped_count"], out)
	}

	assertFileUnchanged(t, dir, "q/q.go", untouched)

	got := fileText(t, dir, "p/p.go")
	for _, gone := range []string{"skipped", "status", "net/http"} {
		if strings.Contains(got, gone) {
			t.Errorf("p.go still has %q:\n%s", gone, got)
		}
	}

	assertFileContains(t, dir, "p/p.go", "names = append(names, strings.ToUpper(\"a\"))")
	assertFileContains(t, dir, "p/p.go", "\t_, err := atoi(\"1\")\n\tif err != nil {")
	assertFileContains(t, dir, "p/p.go", "for range items {\n\t\ttotal++\n\t}")
	goVets(t, dir, "")
}
