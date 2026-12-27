package navigation

import (
	gotypes "go/types"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// The set the MCP server loads types dependencies from export data.
func TestDescribe_ReadsDocCommentsOfDependenciesFromSource(t *testing.T) {
	root := t.TempDir()

	for name, content := range map[string]string{
		"go.mod": "module example.com/a\n\ngo 1.22\n",
		"a.go":   "package a\n\nimport \"strings\"\n\nvar _ strings.Builder\n\nvar _ = strings.ToUpper\n",
	} {
		err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}

	set, err := analysis.LoadWorkspaceSet(root, analysis.DefaultBuildConfig(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	v := set.Primary()
	v.Parser.EnsureAllTypeChecked(v.Workspace)
	strings := v.TypesPackage("strings")

	for name, want := range map[string]string{
		"ToUpper": "func strings.ToUpper(s string) string",
		"Builder": "",
	} {
		d := Describe(v, strings.Scope().Lookup(name), (*gotypes.Package).Name)
		if d.Doc == "" || want != "" && d.Code != want {
			t.Errorf("%s: %+v", name, d)
		}
	}
}
