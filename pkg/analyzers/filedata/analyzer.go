// Package filedata provides an analyzer that makes raw file content available
// to downstream analyzers via pass.ResultOf.
package filedata

import (
	"fmt"
	"go/ast"
	"reflect"

	"golang.org/x/tools/go/analysis"
)

// Data holds the raw content of a pass's files.
type Data struct {
	// Content is keyed by file, not name: a //line directive changes the name
	// token.FileSet.Position reports.
	Content map[*ast.File][]byte
}

// Analyzer reads each file of the pass through pass.ReadFile.
var Analyzer = &analysis.Analyzer{
	Name:             "filedata",
	RunDespiteErrors: true,
	Doc:              "provides raw file content to downstream analyzers",
	Run:              run,
	ResultType:       reflect.TypeFor[*Data](),
}

func run(pass *analysis.Pass) (any, error) {
	data := &Data{Content: make(map[*ast.File][]byte, len(pass.Files))}

	for _, file := range pass.Files {
		name := pass.Fset.File(file.FileStart).Name()

		content, err := pass.ReadFile(name)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}

		data.Content[file] = content
	}

	return data, nil
}
