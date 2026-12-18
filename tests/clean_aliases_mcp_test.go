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
		"b/b.go": "package b\n\nimport os \"os\"\n\nvar B = os.Args\n",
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
	mustBuild(t, dir)
}
