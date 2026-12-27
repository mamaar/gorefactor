package analysis

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/mod/modfile"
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

// IsModuleFile reports whether path is a go.mod or go.work file or its sums.
func IsModuleFile(path string) bool {
	switch filepath.Base(path) {
	case "go.mod", "go.sum", "go.work", "go.work.sum":
		return true
	}

	return false
}

// HasGoMod reports whether dir is the root of a module.
func HasGoMod(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "go.mod"))
	return err == nil
}

// ModuleDirs returns the folders at and below root that hold a go.mod, outside
// those the go tool ignores, in path order. A folder below root that cannot be
// read is passed over.
func ModuleDirs(root string) ([]string, error) {
	var dirs []string

	err := WalkTree(root, func(path string, d fs.DirEntry, err error) error {
		switch {
		case unreadable(root, path, err):
			dirs = slices.DeleteFunc(dirs, func(dir string) bool { return dir == path })
			return filepath.SkipDir
		case err != nil:
			return err
		case !d.IsDir():
			return nil
		case InSkippedDir(root, path):
			return filepath.SkipDir
		case HasGoMod(path):
			dirs = append(dirs, path)
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("find modules: %w", err)
	}

	return dirs, nil
}

// WalkTree is filepath.WalkDir, but follows root if it is a symlink. The paths
// below are spelled with root as given.
func WalkTree(root string, visit fs.WalkDirFunc) error {
	root = filepath.Clean(root)

	// The trailing separator has the link followed, and only the root's own path keeps it.
	return filepath.WalkDir(root+string(filepath.Separator), func(path string, d fs.DirEntry, err error) error {
		return visit(filepath.Clean(path), d, err)
	})
}

// unreadable reports whether err says that path, below root, may not be read.
func unreadable(root, path string, err error) bool {
	return errors.Is(err, fs.ErrPermission) && path != root
}

// GoModFile returns the go.mod file in dir or its closest parent holding one,
// or "".
func GoModFile(dir string) string { return closestFile(dir, "go.mod") }

// GoWorkFile returns the go.work file in dir or its closest parent holding
// one, or "".
func GoWorkFile(dir string) string { return closestFile(dir, "go.work") }

func closestFile(dir, name string) string {
	for {
		path := filepath.Join(dir, name)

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

// outsideGoWork reports whether a go.work applies at the module root that does
// not use the module. The go tool then lists none of its packages.
func outsideGoWork(root string) bool {
	work := GoWorkFile(root)
	if work == "" || os.Getenv("GOWORK") != "" {
		return false
	}

	content, err := os.ReadFile(work)
	if err != nil {
		return false
	}

	// The go tool reports a malformed file.
	parsed, err := modfile.ParseWork(work, content, nil)
	if err != nil {
		return false
	}

	module, err := os.Stat(root)
	if err != nil {
		return false
	}

	for _, use := range parsed.Use {
		dir := filepath.FromSlash(use.Path)
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(filepath.Dir(work), dir)
		}

		used, err := os.Stat(dir)
		if err == nil && os.SameFile(module, used) {
			return false
		}
	}

	return true
}

// ModuleFilesChanged reports whether go.mod, go.sum or the go.work in force
// differ on disk from when s was loaded. The set does not follow such a
// change: load it again.
func (s *WorkspaceSet) ModuleFilesChanged() bool {
	return !maps.Equal(s.moduleFiles, readModuleFiles(s.root))
}
