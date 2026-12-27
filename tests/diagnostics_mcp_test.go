package tests_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/navigation"
	"github.com/mamaar/gorefactor/tests/mcptest"
)

// diagnosticsOf returns "file:line severity source: message" of each.
func diagnosticsOf(t *testing.T, sess *mcptest.Session, dir string, args map[string]any) []string {
	t.Helper()

	var out []string

	for _, d := range callJSON(t, sess, "diagnostics", args)["diagnostics"].([]any) {
		m := d.(map[string]any)

		file, err := filepath.Rel(dir, m["file"].(string))
		if err != nil {
			t.Fatal(err)
		}

		out = append(out, fmt.Sprintf("%s:%v %v %v: %v", file, m["line"], m["severity"], m["source"], m["message"]))
	}

	return out
}

func wantDiagnostics(t *testing.T, got []string, want ...string) {
	t.Helper()

	same := slices.EqualFunc(got, want, strings.HasPrefix)
	if !same {
		t.Errorf("diagnostics:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestDiagnostics_ReportsCompilerErrorsOfEveryConfiguration(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"go.mod":       "module example.com/d\n\ngo 1.24\n",
		"a/a.go":       "package a\n\nfunc F() {}\n",
		"a/a_plan9.go": "package a\n\nvar x int = \"\"\n",
		"a/a_test.go":  "package a\n\nfunc g() { undefined() }\n",
		"b/b.go":       "package b\n\nfunc F( {}\n",
		"c/c.go":       "package c\n\nimport \"example.com/d/b\"\n\nvar _ = b.F\n",
		// A module of its own, with requirements the workspace does not have.
		"n/go.mod":     "module example.com/n\n\ngo 1.24\n\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => ./dep\n",
		"n/n.go":       "package n\n\nimport \"example.com/dep\"\n\nvar _ = dep.X\n",
		"n/dep/go.mod": "module example.com/dep\n\ngo 1.24\n",
		"n/dep/dep.go": "package dep\n\nconst X = 1\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	wantDiagnostics(t, diagnosticsOf(t, sess, dir, nil),
		"a/a_plan9.go:3 error compiler: cannot use",
		"a/a_test.go:3 error compiler: undefined: undefined",
		"b/b.go:3 error syntax: ",
	)

	wantDiagnostics(t, diagnosticsOf(t, sess, dir, map[string]any{"package": "b"}),
		"b/b.go:3 error syntax: ")

	res := callTool(t, sess, "diagnostics", map[string]any{"package": "nowhere"})
	if !res.IsError {
		t.Error("an unknown package is accepted")
	}
}

func TestDiagnostics_ReportsFindingsAsTheFilesChange(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"go.mod": "module example.com/d\n\ngo 1.24\n",
		"a/a.go": "package a\n\nfunc F() {\n\treturn\n\tprintln()\n}\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	wantDiagnostics(t, diagnosticsOf(t, sess, dir, nil),
		"a/a.go:3 hint unusedexport: exported function F",
		"a/a.go:5 warning unreachable: unreachable code",
	)

	err := os.WriteFile(filepath.Join(dir, "a/a.go"), []byte("package a\n\nimport \"os\"\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	wantDiagnostics(t, diagnosticsOf(t, sess, dir, nil), "a/a.go:3 error compiler: \"os\" imported and not used")
}

func TestDiagnostics_ListsAFailingAnalyzerBesideWhatOthersFind(t *testing.T) {
	list := navigation.PackageAnalyzers
	panics := &analysis.Analyzer{Name: "panics", Doc: "panics", Run: func(*analysis.Pass) (any, error) { panic("boom") }}
	navigation.PackageAnalyzers = slices.Concat([]*analysis.Analyzer{panics}, list)

	t.Cleanup(func() { navigation.PackageAnalyzers = list })

	dir := writeInlineWorkspace(t, map[string]string{
		"go.mod": "module example.com/d\n\ngo 1.24\n",
		"a/a.go": "package a\n\nfunc F() {\n\treturn\n\tprintln()\n}\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "diagnostics", map[string]any{"package": "a"})

	failures, _ := out["failures"].([]any)
	if out["total_count"] == 0.0 || len(failures) != 1 || !strings.Contains(failures[0].(string), "boom") {
		t.Errorf("diagnostics %v, failures %v", out["diagnostics"], failures)
	}
}
