package analysis

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
)

// SyncDependencies takes in changes to files of packages outside the
// workspaces that leave their listing as it is: each file maps to its import
// path, or "". The changed packages and those that import them are checked
// again on next use. It reports false, having done nothing, when the set must be
// loaded again instead. Nothing else may use the set meanwhile.
func (s *WorkspaceSet) SyncDependencies(files map[string]string) bool {
	views := s.BuiltViews()
	affected := make([]map[*externalPackage]bool, len(views))

	for i, v := range views {
		ext := v.Parser.importer.ext
		if ext == nil {
			continue
		}

		var ok bool

		affected[i], ok = ext.affectedBy(v.Config, files)
		if !ok {
			return false
		}
	}

	for i, v := range views {
		if len(affected[i]) == 0 {
			continue
		}

		v.Parser.importer.ext.uncheck(affected[i])
		v.forgetImportersOf(affected[i])
	}

	return true
}

// affectedBy returns the packages that hold one of files and those that import
// them, and whether checking them again takes the change in.
func (s *externalSet) affectedBy(cfg BuildConfig, files map[string]string) (map[*externalPackage]bool, bool) {
	var changed []*externalPackage

	for path, importPath := range files {
		var holders []*externalPackage

		for _, n := range s.byID {
			if slices.Contains(n.sources, path) {
				holders = append(holders, n)
			}
		}

		if len(holders) == 0 {
			// A new file, or a package that could not be read.
			if s.lists(importPath) || s.hasDir(filepath.Dir(path)) {
				return nil, false
			}

			continue
		}

		if !s.headerKept(cfg, path, holders) {
			return nil, false
		}

		changed = append(changed, holders...)
	}

	importedBy := make(map[*externalPackage][]*externalPackage)

	for _, n := range s.byID {
		for _, dep := range n.imports {
			importedBy[dep] = append(importedBy[dep], n)
		}
	}

	affected := make(map[*externalPackage]bool)

	for len(changed) > 0 {
		n := changed[0]
		changed = changed[1:]

		if affected[n] {
			continue
		}

		// Export data cannot be made anew here.
		if n.export != "" || n.meta.Types != nil {
			return nil, false
		}

		affected[n] = true
		changed = append(changed, importedBy[n]...)
	}

	return affected, true
}

// headerKept reports whether the file at path still belongs to holders: it is
// built, names their package and imports nothing they did not.
func (s *externalSet) headerKept(cfg BuildConfig, path string, holders []*externalPackage) bool {
	content, err := s.overlay.ReadFile(path)
	if err != nil {
		return false
	}

	f, err := parser.ParseFile(token.NewFileSet(), path, content, parser.ImportsOnly|parser.ParseComments)
	if err != nil || !cfg.MatchesFile(&SourceFile{Dir: filepath.Dir(path), Name: filepath.Base(path), Content: content, AST: f}) {
		return false
	}

	for _, n := range holders {
		if f.Name.Name != n.meta.Name {
			return false
		}

		for _, spec := range f.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil || imported != "C" && n.imports[imported] == nil {
				return false
			}
		}
	}

	return true
}

// uncheck drops the types of packages and the files they were checked from.
func (s *externalSet) uncheck(packages map[*externalPackage]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for n := range packages {
		for _, f := range n.parsed {
			s.fset.RemoveFile(f)
		}

		n.parsed, n.types, n.methods, n.checked = nil, nil, nil, false
		delete(s.types, n.meta.PkgPath)
	}

	if s.inspected != nil && packages[s.inspected.pkg] {
		s.forgetInspected()
	}
}

// forgetInspected drops the last package Inspect was called on. s.mu must be held.
func (s *externalSet) forgetInspected() {
	for _, f := range s.inspected.files {
		s.fset.RemoveFile(s.fset.File(f.FileStart))
	}

	s.inspected = nil
}

// forgetImportersOf drops what v knows of the workspace packages that import
// one of packages, directly or not.
func (v *View) forgetImportersOf(packages map[*externalPackage]bool) {
	paths := make(map[string]bool, len(packages))
	for n := range packages {
		paths[n.meta.PkgPath] = true
	}

	var direct []string

	for dir, pkg := range v.Workspace.Packages {
		if slices.ContainsFunc(importsOf(pkg), func(path string) bool { return paths[path] }) {
			direct = append(direct, dir)
		}
	}

	v.Parser.InvalidateImporters(v.Workspace, direct)

	for _, dir := range slices.Concat(direct, Importers(v.Workspace, direct)) {
		v.Resolver.InvalidateCacheForPackage(dir)
	}

	v.InvalidateReferenceIndex()
	v.InvalidateDerived()
}
