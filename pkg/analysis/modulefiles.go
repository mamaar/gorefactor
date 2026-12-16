package analysis

import (
	"maps"
	"os"
	"path/filepath"
)

// readModuleFiles returns the content, by path, of the files under and above
// root that decide its module and dependencies. Files that cannot be read are
// absent.
func readModuleFiles(root string) map[string]string {
	paths := []string{filepath.Join(root, "go.mod"), filepath.Join(root, "go.sum")}

	work := GoWorkFile(root)
	if work != "" {
		paths = append(paths, work, work+".sum")
	}

	contents := make(map[string]string)

	for _, path := range paths {
		content, err := os.ReadFile(path)
		if err == nil {
			contents[path] = string(content)
		}
	}

	return contents
}

// HasGoMod reports whether dir is the root of a module.
func HasGoMod(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "go.mod"))
	return err == nil
}

// GoWorkFile returns the go.work file in dir or its closest parent holding
// one, or "".
func GoWorkFile(dir string) string {
	for {
		path := filepath.Join(dir, "go.work")

		_, err := os.Stat(path)
		if err == nil {
			return path
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}

		dir = parent
	}
}

// ModuleFilesChanged reports whether go.mod, go.sum or the go.work in force
// differ on disk from when s was loaded. The set does not follow such a
// change: load it again.
func (s *WorkspaceSet) ModuleFilesChanged() bool {
	return !maps.Equal(s.moduleFiles, readModuleFiles(s.root))
}
