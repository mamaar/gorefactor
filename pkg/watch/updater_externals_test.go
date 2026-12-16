package watch

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/fsnotify/fsnotify"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// bufio must come from the universe ext was checked in, or Take rejects it.
func TestUpdater_ModifyAddingAnImportResolvesIt(t *testing.T) {
	tmp := t.TempDir()
	for name, content := range map[string]string{
		"ext/go.mod":   "module example.org/ext\n\ngo 1.22\n",
		"ext/ext.go":   "package ext\n\nimport \"io\"\n\nfunc Take[T any](func(io.Reader) T) {}\n",
		"other/go.mod": "module example.org/other\n\ngo 1.22\n",
		"other/o.go":   "package other\n\nfunc F() {}\n",
		"m/go.mod": `module example.com/m

go 1.22

require (
	example.org/ext v0.0.0
	example.org/other v0.0.0
)

replace (
	example.org/ext => ../ext
	example.org/other => ../other
)
`,
		"m/a/a.go": "package a\n\nimport \"example.org/ext\"\n\nvar F = ext.Take[int]\n",
	} {
		writeFile(t, filepath.Join(tmp, name), content)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	set, err := analysis.LoadWorkspaceSet(filepath.Join(tmp, "m"), analysis.DefaultBuildConfig(), logger)
	if err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(tmp, "m", "a")
	typedPackage(t, set.Primary(), dir)

	path := filepath.Join(dir, "a.go")
	writeFile(t, path, `package a

import (
	"bufio"

	"example.org/ext"
	"example.org/other"
)

func init() {
	ext.Take(bufio.NewReader)
	other.F()
}
`)
	NewUpdater(set, logger).HandleChanges([]ChangeEvent{{Path: path, Op: fsnotify.Write}})
	typedPackage(t, set.Primary(), dir)
}
