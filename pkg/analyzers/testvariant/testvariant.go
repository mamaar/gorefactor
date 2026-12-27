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

// Pending reports whether pass covers a package without all of its in-package
// test files. The standard driver analyzes it again with them, and only then is
// everything that uses the package's declarations seen; analyzers.Run drops
// those with type errors for good. It assumes tests are
// loaded, so analyzers that ask report nothing for such a package under
// gorefactor-lint -test=false.
func Pending(pass *analysis.Pass) bool {
	if len(pass.Files) == 0 {
		return false
	}

	covered := make(map[string]bool, len(pass.Files))
	tested := false

	for _, file := range pass.Files {
		name := pass.Fset.File(file.FileStart).Name()
		covered[name] = true
		tested = tested || strings.HasSuffix(name, "_test.go")
	}

	dir := filepath.Dir(pass.Fset.File(pass.Files[0].FileStart).Name())

	tests, err := filepath.Glob(filepath.Join(dir, "[^_.]*_test.go"))
	if err != nil {
		return false // dir itself holds a malformed pattern
	}

	return slices.ContainsFunc(tests, func(name string) bool {
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.PackageClauseOnly)

		return err == nil && !covered[name] && file.Name.Name == pass.Pkg.Name() && built(pass, name, tested)
	})
}

// built reports whether the build configuration of pass includes a test file.
// The standard driver names the files it leaves out, by the tags in GOFLAGS too,
// but not to a pass over an external test package, one with tested files.
// analyzers.Run sets neither those nor Module, and uses the default tags.
func built(pass *analysis.Pass, name string, tested bool) bool {
	if pass.Module != nil {
		if slices.Contains(pass.IgnoredFiles, name) {
			return false
		}

		if !tested {
			return true
		}
	}

	ok, err := build.Default.MatchFile(filepath.Dir(name), filepath.Base(name))

	return ok && err == nil
}
