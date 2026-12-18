package mutation

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// IgnoreFile lists the mutants that are equivalent to the original code, as a
// JSON object from ID to reason. The path is relative to the workspace root.
const IgnoreFile = ".gorefactor/mutation-ignore.json"

// Ignored returns the entries of the IgnoreFile under root, none if it does not exist.
func Ignored(root string) (map[string]string, error) {
	ignored := make(map[string]string)

	content, err := os.ReadFile(filepath.Join(root, IgnoreFile))
	if errors.Is(err, fs.ErrNotExist) {
		return ignored, nil
	}

	if err != nil {
		return nil, fmt.Errorf("read ignored mutants: %w", err)
	}

	err = json.Unmarshal(content, &ignored)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", IgnoreFile, err)
	}

	return ignored, nil
}

// Ignore adds the mutant with the given ID to the IgnoreFile, or changes its
// reason, and returns it. The ID must be one the current code has.
func Ignore(v *analysis.View, id, reason string) (Mutant, error) {
	ws := v.Workspace

	file, _, _ := strings.Cut(id, ":")

	pkg := ws.Packages[filepath.Join(ws.RootPath, filepath.FromSlash(path.Dir(file)))]
	if pkg == nil {
		return Mutant{}, fmt.Errorf("mutant %q: %w", id, errNoSuchPackage)
	}

	v.Parser.EnsureTypeChecked(ws, pkg)

	mutants, err := Generate(ws, pkg)
	if err != nil {
		return Mutant{}, err
	}

	i := slices.IndexFunc(mutants, func(m Mutant) bool { return m.ID == id })
	if i < 0 {
		return Mutant{}, fmt.Errorf("no mutant %q: the code may have changed since the run", id)
	}

	ignored, err := Ignored(ws.RootPath)
	if err != nil {
		return Mutant{}, err
	}

	ignored[id] = reason

	content, err := json.MarshalIndent(ignored, "", "  ")
	if err != nil {
		return Mutant{}, fmt.Errorf("write ignored mutants: %w", err)
	}

	name := filepath.Join(ws.RootPath, IgnoreFile)

	err = errors.Join(os.MkdirAll(filepath.Dir(name), 0o755), os.WriteFile(name+".tmp", append(content, '\n'), 0o644))
	if err != nil {
		return Mutant{}, fmt.Errorf("write ignored mutants: %w", err)
	}

	err = os.Rename(name+".tmp", name)
	if err != nil {
		return Mutant{}, fmt.Errorf("write ignored mutants: %w", err)
	}

	return mutants[i], nil
}
