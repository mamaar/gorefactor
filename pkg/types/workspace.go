package types

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// Workspace represents a complete Go workspace (module or GOPATH)
type Workspace struct {
	RootPath string
	Module   *Module
	// Modules holds the module path of each module directory, "" without a
	// go.mod. It is set for a workspace loaded as several modules, whose
	// RootPath is the folder around them and Module the first of them.
	Modules      map[string]string
	Packages     map[string]*Package // filesystem path -> Package
	ImportToPath map[string]string   // import path -> filesystem path
	FileSet      *token.FileSet
	Dependencies *DependencyGraph

	// BuildConfig is the Key() of the analysis.BuildConfig the packages were
	// selected under.
	BuildConfig string

	// DependencyInterfaceMethods returns the names of the methods that the
	// package-level interfaces of the dependencies at paths declare, unexported
	// interfaces included. Nil in a workspace that was not loaded by a parser.
	DependencyInterfaceMethods func(paths []string) map[string]bool

	// OtherFiles lists the assembly, C and other non-Go sources of a directory,
	// split by whether BuildConfig builds them. Nil like the above.
	OtherFiles func(dir string) (built, ignored []string, err error)

	// BlankImport returns where a file, built or not, first imports the package
	// at importPath for its effects. Nil like the above.
	BlankImport func(importPath string) (file string, line int, ok bool)
}

// Package represents a single Go package
type Package struct {
	Path       string           // Filesystem path
	ImportPath string           // Go import path (e.g., "github.com/foo/bar")
	Name       string           // Package name
	Dir        string           // Filesystem directory
	Files      map[string]*File // filename -> File
	Symbols    *SymbolTable
	Imports    []string         // Direct imports
	TestFiles  map[string]*File // Test files

	// IgnoredFiles holds the Go files of Dir that BuildConfig leaves out of
	// Files and TestFiles, by name. Their AST may be nil or partial.
	IgnoredFiles map[string]*File

	TypesInfo *gotypes.Info // Semantic type info (may be nil if type-checking failed)

	// TypesPkg is the type-checked package. go/types.Config.Check returns a
	// non-nil, Complete() package even when checking fails (partial results
	// from whatever it managed to resolve), so this is populated on both
	// success and failure once TypesChecked is true. It stays nil only for
	// packages that had zero parseable files to check at all.
	TypesPkg *gotypes.Package

	// ExternalTestTypesPkg is the separately checked `package x_test` of this
	// directory, whose scope tree TypesPkg does not contain. Nil when there are
	// no external test files or none checked.
	ExternalTestTypesPkg *gotypes.Package

	// ExternalTestTypesInfo is the full type information of ExternalTestTypesPkg.
	// Its Defs, Uses and Types are also merged into TypesInfo. Nil when the
	// external check reported an error.
	ExternalTestTypesInfo *gotypes.Info

	// TypesChecked reports whether a type-check attempt has run to completion,
	// success or failure. This is the memoisation guard used by
	// (*analysis.GoParser).EnsureTypeChecked/TypeCheckPackage and by
	// workspaceImporter.Import. Guarding on TypesPkg != nil instead would
	// treat "checked and failed" as "never checked" and so re-check — and
	// recursively re-check every dependency of — any failing package on every
	// import, which is exponential over a deep import graph.
	TypesChecked bool

	// TypesErr is the error returned by go/types.Config.Check, or nil when the
	// package checked cleanly. Consumers that need to know whether
	// TypesInfo/TypesPkg are complete rather than best-effort should consult
	// this rather than inferring it from nil-ness.
	TypesErr error

	// ExcludedTestFiles maps the name of each test file left out of TypesInfo
	// to the first type error located in it. Defs and Uses hold nothing for
	// these files, so lookups by go/types object identity do not see them.
	ExcludedTestFiles map[string]error

	// ProductionErrs maps the name of each non-test file to the first type
	// error located in it. TypesInfo holds only what the checker resolved in
	// such a file: identifiers inside erroring expressions may be absent.
	ProductionErrs map[string]error

	// UnattributedTestErr is set when dropping the test files that carry errors
	// did not settle and every remaining test file was dropped. Files without
	// an error of their own then map to this error in ExcludedTestFiles.
	UnattributedTestErr error

	// Errors holds every type error of the package as checked with its test
	// files, those of the files then dropped included.
	Errors []gotypes.Error
}

// File represents a single Go source file
type File struct {
	Path            string
	Package         *Package
	AST             *ast.File
	OriginalContent []byte
	Generated       bool // carries a Go generated-code header
}

// Module represents Go module information
type Module struct {
	Path    string
	Version string
	GoMod   string // Contents of go.mod
}

// DependencyGraph represents package dependencies. Keys are always
// filesystem paths.
type DependencyGraph struct {
	// PackageImports lists the raw import strings of each package's non-test
	// files, including stdlib and third-party; sorted.
	PackageImports map[string][]string
	// PackageDeps lists the workspace-local packages (filesystem paths) each
	// package transitively imports from non-test files; sorted.
	PackageDeps map[string][]string
	// ImportCycles holds one closed path (first == last, filesystem paths)
	// per production import cycle, starting at its smallest path; sorted.
	ImportCycles [][]string
	// TestImportCycles holds closed paths, starting at package P, where an
	// in-package test import of P leads back to P through production edges.
	// They break go vet and go test but not go build.
	TestImportCycles [][]string
}

// ErrFileNotFound is returned by FindFile when no file matches.
var ErrFileNotFound = errors.New("file not found in workspace")

// FindFile returns the file a caller named, test files included, and its
// package. path may be absolute, workspace-relative, or a bare file name. A
// bare name must match exactly one file in the workspace: more is an
// InvalidOperation error naming the matches. No match is ErrFileNotFound.
func (ws *Workspace) FindFile(path string) (*File, *Package, error) {
	clean := filepath.Clean(path)
	exact := []func(f *File) bool{
		func(f *File) bool { return f.Path == path || f.Path == clean },
		func(f *File) bool {
			rel, err := filepath.Rel(ws.RootPath, f.Path)
			return err == nil && rel == clean
		},
	}
	type hit struct {
		file *File
		pkg  *Package
	}
	var named []hit

	for _, dir := range slices.Sorted(maps.Keys(ws.Packages)) {
		pkg := ws.Packages[dir]
		for _, files := range []map[string]*File{pkg.Files, pkg.TestFiles} {
			for _, f := range files {
				if filepath.Base(f.Path) == path {
					named = append(named, hit{f, pkg})
				}
			}
		}
	}

	for _, match := range exact {
		for _, dir := range slices.Sorted(maps.Keys(ws.Packages)) {
			pkg := ws.Packages[dir]
			for _, files := range []map[string]*File{pkg.Files, pkg.TestFiles} {
				for _, f := range files {
					if match(f) {
						return f, pkg, nil
					}
				}
			}
		}
	}

	switch len(named) {
	case 0:
		return nil, nil, ErrFileNotFound
	case 1:
		return named[0].file, named[0].pkg, nil
	}

	paths := make([]string, len(named))
	for i, h := range named {
		paths[i] = h.file.Path
	}

	slices.Sort(paths)

	return nil, nil, &RefactorError{
		Type:    InvalidOperation,
		Message: fmt.Sprintf("ambiguous source file %s: matches %s; pass a full path", path, strings.Join(paths, ", ")),
	}
}
