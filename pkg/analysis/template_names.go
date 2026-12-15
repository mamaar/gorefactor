package analysis

import (
	"go/ast"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/mamaar/gorefactor/pkg/types"
)

var (
	templateAction   = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	templateSelector = regexp.MustCompile(`\.([A-Z][A-Za-z0-9_]*)`)
)

// templateNames returns the exported names that template actions select in
// the non-test string literals of ws and the files they embed. Ceiling: text
// read from disk at run time (ParseFiles, ParseGlob) is not seen.
func templateNames(ws *types.Workspace) map[string]bool {
	names := make(map[string]bool)

	for _, pkg := range ws.Packages {
		for _, file := range pkg.Files {
			if file.AST == nil {
				continue
			}

			ast.Inspect(file.AST, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if ok && lit.Kind == token.STRING {
					addTemplateNames(names, lit.Value)
				}

				return true
			})

			for _, path := range embeddedFiles(pkg.Dir, file.AST) {
				// A file go:embed matches but cannot read fails the build as well.
				content, err := os.ReadFile(path)
				if err == nil {
					addTemplateNames(names, string(content))
				}
			}
		}
	}

	return names
}

func addTemplateNames(names map[string]bool, text string) {
	for _, action := range templateAction.FindAllString(text, -1) {
		for _, m := range templateSelector.FindAllStringSubmatch(action, -1) {
			names[m[1]] = true
		}
	}
}

// embeddedFiles returns the files the //go:embed directives of file match,
// relative to the package directory dir.
func embeddedFiles(dir string, file *ast.File) []string {
	var paths []string

	for _, group := range file.Comments {
		for _, c := range group.List {
			patterns, ok := strings.CutPrefix(c.Text, "//go:embed ")
			if !ok {
				continue
			}

			for pattern := range strings.FieldsSeq(patterns) {
				pattern = strings.TrimPrefix(strings.Trim(pattern, "\"`"), "all:")
				matches, _ := filepath.Glob(filepath.Join(dir, pattern)) // only ErrBadPattern, which go build rejects too

				for _, m := range matches {
					paths = append(paths, filesUnder(m)...)
				}
			}
		}
	}

	return paths
}

// filesUnder returns path when it is a file, else the files below it.
func filesUnder(path string) []string {
	var files []string

	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
		}

		return nil
	})

	return files
}
