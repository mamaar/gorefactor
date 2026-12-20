package analysis

import (
	"go/ast"
	"go/token"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/mamaar/gorefactor/pkg/types"
)

var (
	templateAction   = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	templateSelector = regexp.MustCompile(`\.([A-Z][A-Za-z0-9_]*)`)
)

// TemplateNames returns the exported names that template actions select in
// the non-test string literals of ws and the files they embed. Ceiling: text
// read from disk at run time (ParseFiles, ParseGlob) is not seen.
func TemplateNames(ws *types.Workspace) map[string]bool {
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

			for path := range embeddedFiles(pkg.Dir, file.AST) {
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

// EmbeddedSources returns, by path, the Go files that //go:embed directives of
// ws embed, tests included, each with a directive that does. The text of such a
// file goes where no reference to its declarations is seen.
func EmbeddedSources(ws *types.Workspace) map[string]ImplicitUse {
	uses := embeddedSources(ws)

	for _, pkg := range ws.Packages {
		addEmbeddedSources(uses, pkg.Dir, pkg.TestFiles)
	}

	return uses
}

// embeddedSources is EmbeddedSources without the directives of test files.
func embeddedSources(ws *types.Workspace) map[string]ImplicitUse {
	uses := make(map[string]ImplicitUse)
	for _, pkg := range ws.Packages {
		addEmbeddedSources(uses, pkg.Dir, pkg.Files)
	}

	return uses
}

func addEmbeddedSources(uses map[string]ImplicitUse, dir string, files map[string]*types.File) {
	for _, file := range files {
		if file.AST == nil {
			continue
		}

		for path, pos := range embeddedFiles(dir, file.AST) {
			if filepath.Ext(path) != ".go" {
				continue
			}

			use, ok := uses[path]
			if !ok || file.Path < use.File.Path {
				uses[path] = ImplicitUse{Pos: pos, File: file, Reason: "go:embed embeds the source that declares it"}
			}
		}
	}
}

// embeddedFiles returns the files the //go:embed directives of file match,
// relative to the package directory dir, each with the position of a directive.
func embeddedFiles(dir string, file *ast.File) map[string]token.Pos {
	paths := make(map[string]token.Pos)

	for pos, pattern := range EmbedPatterns(file) {
		matches, _ := filepath.Glob(filepath.Join(dir, pattern)) // only ErrBadPattern, which go build rejects too

		for _, m := range matches {
			for _, path := range filesUnder(m) {
				paths[path] = pos
			}
		}
	}

	return paths
}

// EmbedPatterns yields the patterns of the //go:embed directives of file, each
// with where its directive is. file may be nil.
func EmbedPatterns(file *ast.File) iter.Seq2[token.Pos, string] {
	return func(yield func(token.Pos, string) bool) {
		if file == nil {
			return
		}

		for _, group := range file.Comments {
			for _, c := range group.List {
				rest, ok := strings.CutPrefix(c.Text, "//go:embed ")
				if !ok {
					continue
				}

				for rest = strings.TrimSpace(rest); rest != ""; rest = strings.TrimSpace(rest) {
					var pattern string

					quoted, err := strconv.QuotedPrefix(rest)
					if err == nil {
						rest = rest[len(quoted):]
						pattern, _ = strconv.Unquote(quoted)
					} else {
						pattern = strings.Fields(rest)[0]
						rest = rest[len(pattern):]
					}

					if !yield(c.Pos(), strings.TrimPrefix(pattern, "all:")) {
						return
					}
				}
			}
		}
	}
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
