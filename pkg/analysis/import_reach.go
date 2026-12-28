package analysis

import (
	"go/ast"
	"strings"
)

// ImportReach tells whether a file's imports can lead to a workspace package,
// and so whether the file can hold a value of a type that package declares.
// Its graph joins the non-test files of each package directory whatever their
// build constraints, so it covers every configuration.
type ImportReach struct {
	views    []*View
	imports  map[string][]string // import path -> paths its files import; built on first use
	modules  []string            // module paths, for imports no view loads
	reaching map[string]map[string]bool
}

// NewImportReach returns an ImportReach over the packages of views.
func NewImportReach(views ...*View) *ImportReach {
	return &ImportReach{views: views, reaching: make(map[string]map[string]bool)}
}

// MayReach reports whether one of file's imports is pkgPath, imports it
// directly or not, or is a package of the workspace's modules no view loads.
func (r *ImportReach) MayReach(file *ast.File, pkgPath string) bool {
	reaching := r.reachingOf(pkgPath)

	for _, imp := range file.Imports {
		path := strings.Trim(imp.Path.Value, "\"`")
		if reaching[path] || r.unknownInModule(path) {
			return true
		}
	}

	return false
}

// reachingOf returns the import paths that lead to pkgPath, itself included.
func (r *ImportReach) reachingOf(pkgPath string) map[string]bool {
	if set, ok := r.reaching[pkgPath]; ok {
		return set
	}

	r.build()

	importedBy := make(map[string][]string)
	set := map[string]bool{pkgPath: true}
	work := []string{pkgPath}

	for from, tos := range r.imports {
		for _, to := range tos {
			importedBy[to] = append(importedBy[to], from)

			if r.unknownInModule(to) && !set[to] {
				set[to] = true
				work = append(work, to)
			}
		}
	}

	for ; len(work) > 0; work = work[1:] {
		for _, from := range importedBy[work[0]] {
			if !set[from] {
				set[from] = true
				work = append(work, from)
			}
		}
	}

	r.reaching[pkgPath] = set

	return set
}

func (r *ImportReach) build() {
	if r.imports != nil {
		return
	}

	r.imports = make(map[string][]string)

	for _, v := range r.views {
		ws := v.Workspace
		if ws.Module != nil {
			r.modules = append(r.modules, ws.Module.Path)
		}

		for _, module := range ws.Modules {
			if module != "" {
				r.modules = append(r.modules, module)
			}
		}

		if v.Parser == nil {
			continue // its packages count as unknown
		}

		for _, pkg := range ws.Packages {
			if _, done := r.imports[pkg.ImportPath]; done {
				continue
			}

			var tos []string

			for _, f := range v.Parser.sources.Dir(pkg.Dir) {
				if f.AST == nil || strings.HasSuffix(f.Name, "_test.go") {
					continue
				}

				for _, imp := range f.AST.Imports {
					tos = append(tos, strings.Trim(imp.Path.Value, "\"`"))
				}
			}

			r.imports[pkg.ImportPath] = tos
		}
	}
}

func (r *ImportReach) unknownInModule(path string) bool {
	if _, known := r.imports[path]; known {
		return false
	}

	for _, m := range r.modules {
		if path == m || strings.HasPrefix(path, m+"/") {
			return true
		}
	}

	return false
}
