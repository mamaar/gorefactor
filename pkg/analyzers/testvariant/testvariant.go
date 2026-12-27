// Package testvariant tells the two passes over a package with in-package tests
// apart.
package testvariant

import (
	"go/build"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// Pending reports whether pass covers a package without its in-package test
// files. The standard driver analyzes it again with them, and only then is
// everything that uses the package's declarations seen. It assumes tests are
// loaded, so analyzers that ask report nothing for such a package under
// gorefactor-lint -test=false.
func Pending(pass *analysis.Pass) bool {
	dir := ""

	for _, file := range pass.Files {
		name := pass.Fset.File(file.FileStart).Name()
		if strings.HasSuffix(name, "_test.go") {
			return false
		}

		if dir == "" {
			dir = filepath.Dir(name)
		}
	}

	if dir == "" {
		return false
	}

	tests, err := filepath.Glob(filepath.Join(dir, "[^_.]*_test.go"))
	if err != nil {
		return false // dir itself holds a malformed pattern
	}

	return slices.ContainsFunc(tests, func(name string) bool {
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.PackageClauseOnly)

		return err == nil && file.Name.Name == pass.Pkg.Name() && built(pass, name)
	})
}

// built reports whether the build configuration of pass includes a test file.
// The standard driver names the files it leaves out, by the tags in GOFLAGS too.
// analyzers.Run sets neither those nor Module, and uses the default tags.
func built(pass *analysis.Pass, name string) bool {
	if pass.Module != nil {
		return !slices.Contains(pass.IgnoredFiles, name)
	}

	ok, err := build.Default.MatchFile(filepath.Dir(name), filepath.Base(name))

	return ok && err == nil
}
