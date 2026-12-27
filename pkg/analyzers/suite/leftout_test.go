package suite_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeModule(t *testing.T, files map[string]string) string {
	t.Helper()

	dir := t.TempDir()

	for name, content := range files {
		path := filepath.Join(dir, name)

		err := os.MkdirAll(filepath.Dir(path), 0o755)
		if err != nil {
			t.Fatal(err)
		}

		err = os.WriteFile(path, []byte(content), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	return dir
}

func TestRunnerAndStandardDriverAgreeOnFilesTheBuildLeavesOut(t *testing.T) {
	const count = "\nimport \"sync/atomic\"\n\nfunc add%s() { atomic.AddInt32(&count, 1) }\n"
	const decl = "\nvar count int32\n"

	dir := writeModule(t, map[string]string{
		"go.mod":         "module example.com/m\n\ngo 1.24\n",
		"a/a.go":         "package a // import \"example.com/old\"\n" + strings.Replace(count, "%s", "", 1) + decl,
		"a/b_windows.go": "package a\n" + strings.Replace(count, "%s", "Windows", 1),
		"a/tag.go":       "//go:build ignore\n// +build ignore\n\npackage a\n",
		"a/_draft.go":    "//go:build ignore\n// +build ignore\n\npackage a\n",
		"a/built.go":     "//go:build !plan9\n// +build !plan9\n\npackage a\n",
		"a/x_test.go":    "package a_test\n",
		"b/b.go":         "package b\n\nfunc F()\n",
		"b/b.s":          "TEXT ·F(SB),0,$0\n\tMOVQ x+0(FP), AX\n\tRET\n",
		"b/w_windows.s":  "//go:wrong\n",
		"c/c.go":         "package c\n" + strings.Replace(count, "%s", "", 1) + decl,
	})

	ours, standard := runnerFindings(t, dir), standardFindings(t, dir)

	for _, want := range []string{"atomictypes", "importcomment", "plusbuild", "asmdecl"} {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(standard)), func(f string) bool { return strings.Contains(f, want) }) {
			t.Errorf("the standard driver reports no %s", want)
		}
	}

	for _, f := range slices.Sorted(maps.Keys(standard)) {
		if !ours[f] {
			t.Errorf("only the standard driver reports %s", f)
		}
	}

	for _, f := range slices.Sorted(maps.Keys(ours)) {
		if !standard[f] {
			t.Errorf("only our runner reports %s", f)
		}
	}
}

// Run drops a test file with a type error, and with it what only that file uses.
func TestRunnerKeepsUnusedSilentWhenATestFileIsDropped(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"go.mod":         "module example.com/m\n\ngo 1.24\n",
		"a/a.go":         "package a\n\nfunc helper() {}\n",
		"a/fine_test.go": "package a\n",
		"a/bad_test.go":  "package a\n\nfunc use() {\n\thelper()\n\tmissing()\n}\n",
	})

	for f := range runnerFindings(t, dir) {
		if strings.Contains(f, "helper is unused") {
			t.Error(f)
		}
	}
}
