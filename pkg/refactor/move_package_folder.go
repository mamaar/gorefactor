package refactor

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// MovePackageToFolder is MovePackage of the package in dir to folder, a
// slash-separated path from root, the folder of its module. Unlike MovePackage
// it refuses wherever the result may not build or may lose a file.
func (e *DefaultEngine) MovePackageToFolder(root, dir, folder string) (*types.RefactoringPlan, error) {
	ws := e.WorkspaceSet().Primary().Workspace

	move, err := e.newFolderMove(root, dir, folder)
	if err != nil {
		return nil, err
	}

	err = move.checkSources()
	if err != nil {
		return nil, err
	}

	plan, err := e.MovePackage(ws, types.MovePackageRequest{
		SourcePackage: move.source, TargetPackage: move.target, KeepOtherName: true,
	})
	if err != nil {
		// Without the layers it passed: the reason is the innermost.
		for errors.Unwrap(err) != nil {
			err = errors.Unwrap(err)
		}

		return nil, &types.RefactorError{Type: types.InvalidOperation, Message: strings.ReplaceAll(err.Error(), root+string(filepath.Separator), "")}
	}

	err = move.checkPlan(plan)
	if err != nil {
		return nil, err
	}

	return plan, nil
}

// folderMove is the move of one package folder within its module.
type folderMove struct {
	tree                 *analysis.SourceTree
	root                 string
	source, target       string // folders
	oldImport, newImport string
}

func refuseFolder(format string, args ...any) error {
	return &types.RefactorError{Type: types.InvalidOperation, Message: "cannot move the package: " + fmt.Sprintf(format, args...)}
}

func (e *DefaultEngine) newFolderMove(root, dir, folder string) (*folderMove, error) {
	cleaned := path.Clean(folder)
	if folder == "" || cleaned == "." || !filepath.IsLocal(filepath.FromSlash(cleaned)) {
		return nil, refuseFolder("%s is not a folder of the module, written from its root", folder)
	}

	for part := range strings.SplitSeq(cleaned, "/") {
		if part == "testdata" || part == "vendor" || strings.HasPrefix(part, ".") || strings.HasPrefix(part, "_") {
			return nil, refuseFolder("go leaves a folder named %s out", part)
		}
	}

	m := &folderMove{tree: e.WorkspaceSet().Sources(), root: root, source: dir, target: filepath.Join(root, filepath.FromSlash(cleaned))}

	var err error

	m.oldImport, err = goImportPath(dir)
	if err != nil {
		return nil, err
	}

	rootImport, err := goImportPath(root)
	if err != nil {
		return nil, err
	}

	m.newImport = path.Join(rootImport, cleaned)

	err = module.CheckImportPath(m.newImport)
	if err != nil {
		return nil, refuseFolder("%s is not an import path: %v", m.newImport, err)
	}

	return m, m.checkFolders(cleaned)
}

// goImportPath is the import path of dir by the go.mod above it.
func goImportPath(dir string) (string, error) {
	file := analysis.GoModFile(dir)
	if len(file) == 0 {
		return "", refuseFolder("%s is in no module", dir)
	}

	content, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", file, err)
	}

	rel, err := filepath.Rel(filepath.Dir(file), dir)
	if err != nil {
		return "", fmt.Errorf("place %s in its module: %w", dir, err)
	}

	return path.Join(modfile.ModulePath(content), filepath.ToSlash(rel)), nil
}

func exists(file string) bool {
	_, err := os.Lstat(file)
	return err == nil
}

func (m *folderMove) checkFolders(cleaned string) error {
	name := filepath.Base(m.target)

	switch {
	case m.source == m.root || exists(filepath.Join(m.source, "go.mod")):
		return refuseFolder("its folder holds go.mod, which stays")
	case m.source == m.target:
		return refuseFolder("it is already in %s", cleaned)
	case name == "main" || name == "init" || strings.HasSuffix(name, "_test"):
		return refuseFolder("a package is not renamed to %s", name)
	}

	at := m.root
	for part := range strings.SplitSeq(cleaned, "/") {
		at = filepath.Join(at, part)

		info, err := os.Lstat(at)
		if os.IsNotExist(err) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("look at the folder: %w", err)
		}

		if !info.IsDir() {
			return refuseFolder("%s is not a folder", at)
		}

		if exists(filepath.Join(at, "go.mod")) {
			return refuseFolder("%s is in another module", cleaned)
		}
	}

	if strings.HasPrefix(m.target, m.source+string(filepath.Separator)) {
		return refuseFolder("%s is a folder that exists inside it", cleaned)
	}

	entries, err := os.ReadDir(m.target)
	if err != nil {
		return fmt.Errorf("look at the folder: %w", err)
	}

	if slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return filepath.Ext(e.Name()) == ".go" }) {
		return refuseFolder("%s already has Go files", cleaned)
	}

	return nil
}

// compiledElsewhere are the sources besides Go that a package is built from.
var compiledElsewhere = []string{
	".c", ".cc", ".cpp", ".cxx", ".m", ".h", ".hh", ".hpp", ".hxx", ".f", ".F", ".for", ".f90",
	".s", ".S", ".sx", ".swig", ".swigcxx", ".syso",
}

// checkSources refuses what a moved file may refer to by a path that changes,
// and files whose imports cannot be read.
func (m *folderMove) checkSources() error {
	entries, err := os.ReadDir(m.source)
	if err != nil {
		return fmt.Errorf("read the package folder: %w", err)
	}

	for _, entry := range entries {
		switch {
		case entry.IsDir():
		case !entry.Type().IsRegular():
			return refuseFolder("%s is not a regular file", entry.Name())
		case slices.Contains(compiledElsewhere, filepath.Ext(entry.Name())):
			return refuseFolder("%s may name paths that would change; move it by hand", entry.Name())
		}
	}

	for _, dir := range m.tree.Dirs() {
		for _, f := range m.tree.Dir(dir) {
			err := m.checkSource(f)
			if err != nil {
				return err
			}
		}
	}

	return m.checkTools()
}

func (m *folderMove) checkSource(f *analysis.SourceFile) error {
	name := m.rel(f.Path)

	for line := range strings.Lines(string(f.Content)) {
		if strings.HasPrefix(line, "//go:linkname") && strings.Contains(line, " "+m.oldImport+".") {
			return refuseFolder("%s has a //go:linkname that names %s", name, m.oldImport)
		}
	}

	switch {
	case f.Dir == m.source && (f.Err != nil || f.AST == nil):
		return refuseFolder("%s does not parse", name)
	case f.Dir == m.source && analysis.ConstraintOf(f).Cgo:
		return refuseFolder(`%s imports "C", whose paths would change`, name)
	case f.Err != nil && (strings.Contains(string(f.Content), strconv.Quote(m.oldImport)) ||
		strings.Contains(string(f.Content), "`"+m.oldImport+"`")):
		return refuseFolder("%s has a syntax error and may import it", name)
	}

	return nil
}

func (m *folderMove) rel(file string) string {
	rel, err := filepath.Rel(m.root, file)
	if err != nil {
		return file
	}

	return rel
}

// checkTools refuses a go.mod that names the package, as a tool directive does.
func (m *folderMove) checkTools() error {
	for _, dir := range m.tree.Dirs() {
		file := filepath.Join(dir, "go.mod")

		content, err := os.ReadFile(file)
		if os.IsNotExist(err) {
			continue
		}

		if err != nil {
			return fmt.Errorf("read %s: %w", file, err)
		}

		if slices.Contains(strings.Fields(string(content)), m.oldImport) {
			return refuseFolder("%s names %s", m.rel(file), m.oldImport)
		}
	}

	return nil
}

// checkPlan refuses moves that leave an import of the old path, make one that
// an internal folder forbids, or change which files are embedded.
func (m *folderMove) checkPlan(plan *types.RefactoringPlan) error {
	moved := make(map[string]string) // by where they come from
	texts := make(map[string]string) // by the file the text is of now

	for _, c := range plan.Changes {
		switch {
		case c.MovedFrom != "":
			moved[c.MovedFrom], texts[c.MovedFrom] = c.File, c.NewText
		case !c.Delete:
			texts[c.File] = c.NewText
		}
	}

	for _, dir := range m.tree.Dirs() {
		if slices.Contains(strings.Split(dir, string(filepath.Separator)), "testdata") {
			continue
		}

		for _, f := range m.tree.Dir(dir) {
			content, ok := texts[f.Path]
			if !ok {
				content = string(f.Content)
			}

			at, ok := moved[f.Path]
			if !ok {
				at = f.Path
			}

			err := m.checkImports(f.Path, at, content)
			if err != nil {
				return err
			}
		}
	}

	return m.checkEmbeds(moved)
}

// checkImports checks the imports of content, the text of the file now at
// from once it is at at.
func (m *folderMove) checkImports(from, at, content string) error {
	// A file that does not parse was checked for the import.
	file, err := parser.ParseFile(token.NewFileSet(), "", content, parser.ImportsOnly)
	if err != nil {
		return nil
	}

	importer := m.newImport
	if from == at || filepath.Dir(from) != m.source {
		importer, err = goImportPath(filepath.Dir(at))
		if err != nil {
			return err
		}
	}

	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return fmt.Errorf("read an import of %s: %w", from, err)
		}

		if imported == m.oldImport {
			return refuseFolder("%s would still import %s", m.rel(from), m.oldImport)
		}

		if (from != at || imported == m.newImport) && !visible(importer, imported) {
			return refuseFolder("%s cannot import %s from %s", m.rel(from), imported, importer)
		}
	}

	return nil
}

// visible reports whether the package at importer may import imported.
func visible(importer, imported string) bool {
	parts := strings.Split(imported, "/")

	for i, part := range slices.Backward(parts) {
		if part == "internal" {
			parent := strings.Join(parts[:i], "/")
			return parent == "" || importer == parent || strings.HasPrefix(importer, parent+"/")
		}
	}

	return true
}

// checkEmbeds refuses a move that changes what a //go:embed pattern matches:
// one of a moved file, or of a package above the old or the new folder. moved
// is where each moved file goes.
func (m *folderMove) checkEmbeds(moved map[string]string) error {
	var within []string // every file below the folder

	err := filepath.WalkDir(m.source, func(file string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			within = append(within, file)
		}

		return err
	})
	if err != nil {
		return fmt.Errorf("look for embedded files: %w", err)
	}

	for _, dir := range m.tree.Dirs() {
		for _, f := range m.tree.Dir(dir) {
			for _, pattern := range embedPatterns(f.AST) {
				matches := func(file string) bool {
					rel, err := filepath.Rel(dir, file)
					return err == nil && filepath.IsLocal(rel) && embedMatches(pattern, filepath.ToSlash(rel))
				}

				if dir == m.source {
					for _, file := range within {
						if _, ok := moved[file]; !ok && matches(file) {
							return refuseFolder("%s embeds %s, which would stay", m.rel(f.Path), m.rel(file))
						}
					}

					continue
				}

				for from, to := range moved {
					if matches(from) || matches(to) {
						return refuseFolder("%s would embed other files: its //go:embed %s matches what moves", m.rel(f.Path), pattern)
					}
				}
			}
		}
	}

	return nil
}

// embedPatterns are the patterns of the //go:embed directives of file.
func embedPatterns(file *ast.File) []string {
	if file == nil {
		return nil
	}

	var patterns []string

	for _, group := range file.Comments {
		for _, c := range group.List {
			rest, ok := strings.CutPrefix(c.Text, "//go:embed ")

			for ok {
				rest = strings.TrimSpace(rest)

				var pattern string

				quoted, err := strconv.QuotedPrefix(rest)

				switch {
				case rest == "":
					ok = false
					continue
				case err == nil:
					rest = rest[len(quoted):]
					pattern, _ = strconv.Unquote(quoted)
				default:
					pattern = strings.Fields(rest)[0]
					rest = rest[len(pattern):]
				}

				patterns = append(patterns, strings.TrimPrefix(pattern, "all:"))
			}
		}
	}

	return patterns
}

// embedMatches reports whether pattern matches file or a folder that holds it.
func embedMatches(pattern, file string) bool {
	for ; file != "."; file = path.Dir(file) {
		matched, err := path.Match(pattern, file)
		if err == nil && matched {
			return true
		}
	}

	return false
}
