package tests_test

import (
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestOrganizeByLayers(t *testing.T) {
	t.Parallel()

	const single = "package app\n\nimport \"fmt\"\n\nvar Print = fmt.Println\n"

	dir := writeInlineWorkspace(t, map[string]string{
		"app/single.go":  single,
		"app/app.go":     "package app\n\nfunc F() {}\n",
		"apple/apple.go": "package apple\n\nfunc F() {}\n",
		"modules/m.go":   "package modules\n\nfunc F() {}\n",
		"pkg/p.go":       "package pkg\n\nfunc F() {}\n",
		"main.go": `package main

import "example.com/threadmcp/app"
import (
	"example.com/threadmcp/apple" // unclassified
	"example.com/threadmcp/modules"
	// the store
	"example.com/threadmcp/pkg"
	"fmt"
)

func main() { app.F(); apple.F(); modules.F(); pkg.F(); fmt.Println() }
`,
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	args := map[string]any{"domain_layer": "modules/", "infrastructure_layer": "pkg", "application_layer": "app", "reorder_imports": true}

	// The second run finds the imports in order and replaces the report.
	for range 2 {
		callJSON(t, sess, "organize_by_layers", args)
		assertFileContains(t, dir, "main.go", `import (
	"fmt"

	"example.com/threadmcp/apple" // unclassified

	// the store
	"example.com/threadmcp/pkg"

	"example.com/threadmcp/modules"

	"example.com/threadmcp/app"
)
`)

		report := fileText(t, dir, "layer_organization.md")

		_, packages, _ := strings.Cut(report, "## Package Classification\n\n")
		if want := "- `.` → Unclassified\n- `app` → Application Layer\n- `apple` → Unclassified\n- `modules` → Domain Layer\n- `pkg` → Infrastructure Layer\n"; packages != want {
			t.Errorf("classification:\n%s\nwant\n%s", packages, want)
		}
	}

	assertFileUnchanged(t, dir, "app/single.go", single)
	mustBuild(t, dir)
}

func TestOrganizeByLayers_LayersLeftOutHoldNothing(t *testing.T) {
	t.Parallel()

	dir := writeInlineWorkspace(t, map[string]string{"a/a.go": "package a\n"})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	callJSON(t, sess, "organize_by_layers", map[string]any{"application_layer": "b"})
	assertFileContains(t, dir, "layer_organization.md", "- `a` → Unclassified\n")
}
