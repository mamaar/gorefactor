package tests_test

import (
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestCleanAliases_RemovesOnlyAliasesThatRepeatThePackageName(t *testing.T) {
	t.Parallel()

	dir := writeInlineWorkspace(t, map[string]string{
		// The folder and the package in it have different names.
		"odd/odd.go": "package even\n\nfunc F() {}\n",
		"a/a.go": `package a

import (
	fmt "fmt"
	str "strings"

	odd "example.com/threadmcp/odd"
)

func A() { fmt.Println(str.ToUpper("a")); odd.F() }
`,
		"a/even.go": "package a\n\nimport even \"example.com/threadmcp/odd\"\n\nvar _ = even.F\n",
		"b/b.go":    "package b\n\nimport os \"os\"\n\nvar B = os.Args\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "clean_aliases", map[string]any{})
	if out["change_count"] != 2.0 {
		t.Errorf("change_count = %v, want 2", out["change_count"])
	}

	assertFileContains(t, dir, "a/a.go", "\t\"fmt\"\n\tstr \"strings\"\n")
	assertFileContains(t, dir, "a/a.go", "\todd \"example.com/threadmcp/odd\"\n")
	assertFileContains(t, dir, "b/b.go", "\t\"os\"\n")
	assertFileContains(t, dir, "a/even.go", "import even \"example.com/threadmcp/odd\"\n")
	mustBuild(t, dir)
}

func TestCleanAliases_LeavesWhatItCannotCheckAndWhatMayBeConfused(t *testing.T) {
	t.Parallel()

	const (
		broken   = "package a\n\nimport fmt \"fmt\"\n\nvar A = fmt.Sprint(missing)\n"
		confused = "package b\n\nimport (\n\t\"example.com/threadmcp/rand\"\n\trand \"math/rand\"\n)\n\nvar B = rand.Int() + dice.N\n"
	)

	dir := writeInlineWorkspace(t, map[string]string{"rand/rand.go": "package dice\n\nvar N int\n", "a/a.go": broken, "b/b.go": confused})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "clean_aliases", map[string]any{"preserve_conflicts": true})

	skipped, _ := out["skipped_sites"].([]any)
	if len(skipped) != 1 || out["change_count"] != 0.0 {
		t.Errorf("%v changes, skipped %v; want none and the import in a.go", out["change_count"], skipped)
	}

	assertFileUnchanged(t, dir, "a/a.go", broken)
	assertFileUnchanged(t, dir, "b/b.go", confused)
}

func TestCleanAliases_CleansTestFiles(t *testing.T) {
	t.Parallel()

	dir := writeInlineWorkspace(t, map[string]string{
		"a/a.go":      "package a\n",
		"a/a_test.go": "package a\n\nimport os \"os\"\n\nvar _ = os.Args\n",
		"a/x_test.go": "package a_test\n\nimport os \"os\"\n\nvar _ = os.Args\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	callJSON(t, sess, "clean_aliases", map[string]any{})
	assertFileContains(t, dir, "a/a_test.go", "\t\"os\"\n")
	assertFileContains(t, dir, "a/x_test.go", "\t\"os\"\n")
	mustBuild(t, dir)
}
