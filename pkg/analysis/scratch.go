package analysis

import (
	"go/ast"
	gotypes "go/types"
)

// CheckScratch type-checks files as the package importPath of dir, against what
// v knows, and keeps nothing: info and the returned package are the caller's.
// What does not type-check is left out of them.
func (v *View) CheckScratch(importPath, dir string, files []*ast.File, info *gotypes.Info) *gotypes.Package {
	p := v.Parser

	p.checkMu.Lock()
	defer p.checkMu.Unlock()

	conf := NewTypesConfig(p.importer, PackageGoVersion(v.Workspace, dir), func(error) {})
	// The package is returned with its errors, which are expected.
	pkg, _ := conf.Check(importPath, v.Workspace.FileSet, files, info)

	return pkg
}
