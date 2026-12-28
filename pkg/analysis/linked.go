package analysis

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
)

// LinkedModules returns dir, the folder of a module, and those of the modules
// that build against its source or whose source it builds against, directly or
// through others: the modules of a go.work, and those a replace directive
// joins. The modules it looks among are modules and what their go.work files
// use. It is an error, naming it, when one that may belong cannot be read.
func LinkedModules(modules []string, dir string) ([]string, error) {
	g := &moduleGraph{edges: make(map[string][]string), broken: make(map[string]error), known: make(map[string]bool)}
	for _, m := range modules {
		g.known[m] = true
	}

	err := g.readGoWorks()
	if err != nil {
		return nil, err
	}

	g.readGoMods()

	linked := []string{dir}
	seen := map[string]bool{dir: true}

	for i := 0; i < len(linked); i++ {
		for _, next := range g.edges[linked[i]] {
			if !seen[next] {
				seen[next] = true
				linked = append(linked, next)
			}
		}
	}

	slices.Sort(linked[1:])

	err = g.unreadable(linked)
	if err != nil {
		return linked, err
	}

	return linked, sharedPath(linked)
}

// sharedPath refuses two modules of one path, whose packages would be one.
func sharedPath(modules []string) error {
	at := make(map[string]string)

	for _, dir := range modules {
		module := readModule(dir)
		if module == nil || module.Path == "" {
			continue
		}

		other, taken := at[module.Path]
		if taken {
			return fmt.Errorf("cannot load the module at %s: the one at %s is %s too", dir, other, module.Path)
		}

		at[module.Path] = dir
	}

	return nil
}

// node returns the spelling under which the folder at dir is known, or dir.
func (g *moduleGraph) node(dir string) string {
	if g.known[dir] {
		return dir
	}

	info, err := os.Stat(dir)
	if err != nil {
		return dir
	}

	for _, known := range slices.Sorted(maps.Keys(g.known)) {
		other, err := os.Stat(known)
		if err == nil && os.SameFile(info, other) {
			return known
		}
	}

	return dir
}

type moduleGraph struct {
	known  map[string]bool
	edges  map[string][]string
	broken map[string]error // why a module's go.mod cannot be followed
}

func (g *moduleGraph) join(a, b string) {
	g.edges[a] = append(g.edges[a], b)
	g.edges[b] = append(g.edges[b], a)
}

// readGoWorks adds the modules that the go.work of a known one uses, and joins them.
func (g *moduleGraph) readGoWorks() error {
	env := os.Getenv("GOWORK")
	if env == "off" {
		return nil
	}

	read := make(map[string]bool)

	for queue := slices.Sorted(maps.Keys(g.known)); len(queue) > 0; queue = queue[1:] {
		path := env
		if path == "" {
			path = GoWorkFile(queue[0])
		}

		if path == "" || read[path] {
			continue
		}

		read[path] = true

		content, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}

		work, err := modfile.ParseWork(path, content, nil)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}

		var used []string

		for _, use := range work.Use {
			used = append(used, g.node(under(filepath.Dir(path), use.Path)))
		}

		for _, m := range used {
			if !g.known[m] {
				g.known[m] = true
				queue = append(queue, m)
			}

			_, err := os.Stat(filepath.Join(m, "go.mod"))
			if err != nil {
				g.broken[m] = fmt.Errorf("%s uses it: %w", path, err)
			}

			g.join(used[0], m)
		}

		for _, r := range work.Replace {
			if r.New.Version == "" && len(used) > 0 {
				g.replace(used[0], under(filepath.Dir(path), r.New.Path))
			}
		}
	}

	return nil
}

// readGoMods joins the known modules that replace one another.
func (g *moduleGraph) readGoMods() {
	for dir := range g.known {
		path := filepath.Join(dir, "go.mod")

		content, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue // a folder without one is no module to join
		}

		var mod *modfile.File
		if err == nil {
			mod, err = modfile.Parse(path, content, nil)
		}

		if err != nil {
			g.broken[dir] = err
			continue
		}

		for _, r := range mod.Replace {
			if r.New.Version == "" {
				g.replace(dir, under(dir, r.New.Path))
			}
		}
	}
}

// replace joins dir with target when that is a known module.
func (g *moduleGraph) replace(dir, target string) {
	target = g.node(target)
	if g.known[target] && target != dir {
		g.join(dir, target)
	}
}

// unreadable returns why a module that is linked, or whose files import one of
// those, cannot be followed.
func (g *moduleGraph) unreadable(linked []string) error {
	for _, dir := range slices.Sorted(maps.Keys(g.broken)) {
		if slices.Contains(linked, dir) || importsOneOf(dir, linked) {
			return fmt.Errorf("cannot load the module at %s: %w", dir, g.broken[dir])
		}
	}

	return nil
}

// importsOneOf reports whether a file below dir names a package of one of modules.
func importsOneOf(dir string, modules []string) bool {
	var paths []string

	for _, m := range modules {
		module := readModule(m)
		if module != nil && module.Path != "" {
			paths = append(paths, strconv.Quote(module.Path), `"`+module.Path+"/")
		}
	}

	found := false

	// What cannot be read holds no import that can be seen.
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil //nolint:nilerr // see above
		case d.IsDir() && InSkippedDir(dir, path):
			return filepath.SkipDir
		case d.IsDir() || !strings.HasSuffix(path, ".go"):
			return nil
		}

		content, err := os.ReadFile(path)
		if err == nil && slices.ContainsFunc(paths, func(p string) bool { return strings.Contains(string(content), p) }) {
			found = true
			return filepath.SkipAll
		}

		return nil
	})

	return found
}

// under resolves path, as a module file writes it, against dir.
func under(dir, path string) string {
	path = filepath.FromSlash(path)
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}

	return filepath.Clean(path)
}
