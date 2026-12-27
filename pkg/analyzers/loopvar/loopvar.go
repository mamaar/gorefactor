// Package loopvar tells which files have the loops of Go 1.22.
package loopvar

import (
	"go/ast"
	"go/version"

	"golang.org/x/tools/go/analysis"
)

// PerIteration reports whether file is of a Go version that declares loop
// variables anew in each iteration and ranges over integers. A file of unknown
// version counts as one.
func PerIteration(pass *analysis.Pass, file *ast.File) bool {
	v := pass.TypesInfo.FileVersions[file]
	if v == "" {
		v = pass.Pkg.GoVersion()
	}

	return v == "" || version.Compare(v, "go1.22") >= 0
}
