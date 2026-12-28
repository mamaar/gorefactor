package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Run with -race.
func TestImporter_ImportsWhileThePackagesAreTypeChecked(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{"go.mod": "module example.com/m\n\ngo 1.22\n"}

	for i := range 6 {
		files[fmt.Sprintf("p%d/p.go", i)] = fmt.Sprintf("package p%d\n\nimport \"example.com/m/p%d\"\n\nvar V = p%d.V\n", i, i+1, i+1)
	}

	files["p6/p.go"] = "package p6\n\nvar V = 1\n"

	for name, content := range files {
		path := filepath.Join(root, name)

		err := os.MkdirAll(filepath.Dir(path), 0o755)
		if err != nil {
			t.Fatal(err)
		}

		err = os.WriteFile(path, []byte(content), 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}

	parser, ws := loadWithConfig(t, root, DefaultBuildConfig())
	importer := parser.Importer()

	var wg sync.WaitGroup

	for i := range 6 {
		wg.Go(func() {
			_, err := importer.Import(fmt.Sprintf("example.com/m/p%d", i))
			if err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() { parser.EnsureTypeChecked(ws, ws.Packages[filepath.Join(root, fmt.Sprintf("p%d", i))]) })
	}

	wg.Wait()
}
