package refactor

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/mod/modfile"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// DiscoverWorkspaceModules walks up from rootPath looking for a go.work file,
// then reads each "use" directory's go.mod to collect workspace module paths.
// Returns nil (not error) if no go.work is found.
func DiscoverWorkspaceModules(rootPath string) ([]string, error) {
	goWorkPath := analysis.GoWorkFile(rootPath)
	if goWorkPath == "" {
		return nil, nil
	}

	content, err := os.ReadFile(goWorkPath)
	if err != nil {
		return nil, fmt.Errorf("discover workspace modules: %w", err)
	}

	work, err := modfile.ParseWork(goWorkPath, content, nil)
	if err != nil {
		return nil, fmt.Errorf("discover workspace modules: %w", err)
	}

	var modules []string

	for _, use := range work.Use {
		dir := filepath.FromSlash(use.Path)
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(filepath.Dir(goWorkPath), dir)
		}

		goMod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("discover workspace modules: %w", err)
		}

		path := modfile.ModulePath(goMod)
		if path != "" {
			modules = append(modules, path)
		}
	}

	return modules, nil
}
