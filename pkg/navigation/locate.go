package navigation

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// locate returns where obj, which is not a builtin, is declared.
func (s *source) locate(obj gotypes.Object) (Location, error) {
	f := s.fset.File(obj.Pos())
	if f == nil {
		return Location{}, ErrNoIdentifier
	}

	offset := f.Offset(obj.Pos())
	at := Location{Path: f.Name(), Offset: offset, End: offset + len(obj.Name())}

	// An import without a name of its own is declared by its path.
	for _, spec := range s.file.Imports {
		if spec.Path.Pos() == obj.Pos() {
			at.End = f.Offset(spec.Path.End())
		}
	}

	return at, nil
}

// packageFiles returns the package names in the files of the package src
// imports as path.
func (n *Navigator) packageFiles(src *source, path string) ([]Location, error) {
	files, err := n.filesOf(src, path)
	if err != nil {
		return nil, err
	}

	var out []Location

	for _, name := range files {
		content, err := n.open.ReadFile(name)
		if err != nil {
			continue
		}

		fset := token.NewFileSet()

		f, err := parser.ParseFile(fset, name, content, parser.PackageClauseOnly)
		if err != nil {
			continue
		}

		at := fset.File(f.Name.Pos()).Offset(f.Name.Pos())
		out = append(out, Location{Path: name, Offset: at, End: at + len(f.Name.Name)})
	}

	return out, nil
}

func (n *Navigator) filesOf(src *source, path string) ([]string, error) {
	if path == "unsafe" {
		file, err := n.standardFile("unsafe/unsafe.go")
		return []string{file}, err
	}

	if src.dep != nil {
		dep := src.dep.Import(path)
		if dep == nil {
			return nil, fmt.Errorf("cannot resolve the import %s", path)
		}

		return dep.Files(), nil
	}

	dir, ok := src.view.Workspace.ImportToPath[path]
	if ok {
		names := slices.Sorted(maps.Keys(src.view.Workspace.Packages[dir].Files))
		for i, name := range names {
			names[i] = filepath.Join(dir, name)
		}

		return names, nil
	}

	dep := src.view.Dependency(path)
	if dep == nil {
		return nil, fmt.Errorf("cannot resolve the import %s", path)
	}

	return dep.Files(), nil
}

// isBuiltin reports whether obj is declared by the language or package unsafe.
func isBuiltin(obj gotypes.Object) bool {
	return obj.Pkg() == nil || obj.Pkg() == gotypes.Unsafe
}

// builtin returns where the standard library documents obj.
func (n *Navigator) builtin(obj gotypes.Object) (Location, error) {
	name := "builtin/builtin.go"
	if obj.Pkg() == gotypes.Unsafe {
		name = "unsafe/unsafe.go"
	}

	path, err := n.standardFile(name)
	if err != nil {
		return Location{}, err
	}

	fset := token.NewFileSet()

	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return Location{}, fmt.Errorf("builtin: %w", err)
	}

	// The only method without a package is the one of error.
	fn, ok := obj.(*gotypes.Func)
	isMethod := ok && fn.Signature().Recv() != nil

	for _, decl := range file.Decls {
		for _, id := range declaredNames(decl, isMethod) {
			if id.Name == obj.Name() {
				f := fset.File(id.Pos())
				return Location{Path: path, Offset: f.Offset(id.Pos()), End: f.Offset(id.End())}, nil
			}
		}
	}

	return Location{}, fmt.Errorf("%s does not declare %s", path, obj.Name())
}

// declaredNames returns the names decl declares, or the methods of the
// interfaces it declares.
func declaredNames(decl ast.Decl, methods bool) []*ast.Ident {
	fn, ok := decl.(*ast.FuncDecl)
	if ok {
		return []*ast.Ident{fn.Name}
	}

	gen, ok := decl.(*ast.GenDecl)
	if !ok {
		return nil
	}

	var names []*ast.Ident

	for _, spec := range gen.Specs {
		switch spec := spec.(type) {
		case *ast.ValueSpec:
			names = append(names, spec.Names...)
		case *ast.TypeSpec:
			iface, ok := spec.Type.(*ast.InterfaceType)
			switch {
			case !methods:
				names = append(names, spec.Name)
			case ok:
				for _, field := range iface.Methods.List {
					names = append(names, field.Names...)
				}
			}
		}
	}

	return names
}

// standardFile returns the path of a standard library file of the toolchain
// the root selects.
func (n *Navigator) standardFile(name string) (string, error) {
	goroot, _, err := n.goDirs()
	if err != nil {
		return "", err
	}

	return filepath.Join(goroot, "src", filepath.FromSlash(name)), nil
}

// goDirs returns the GOROOT and the module cache of the toolchain the root
// selects.
func (n *Navigator) goDirs() (goroot, modcache string, err error) {
	n.gorootMu.Lock()
	defer n.gorootMu.Unlock()

	if n.goroot == "" {
		dir := ""
		if len(n.folders) > 0 {
			dir = n.folders[0]
		}

		n.modcache, err = goEnv(dir, "GOMODCACHE")
		if err != nil {
			return "", "", err
		}

		n.goroot, err = GoRoot(dir)
		if err != nil {
			return "", "", err
		}
	}

	return n.goroot, n.modcache, nil
}

// goPrivate returns the patterns of the module paths that are not public.
func (n *Navigator) goPrivate() (string, error) {
	n.gorootMu.Lock()
	defer n.gorootMu.Unlock()

	if n.goprivate == nil {
		dir := ""
		if len(n.folders) > 0 {
			dir = n.folders[0]
		}

		patterns, err := goEnv(dir, "GOPRIVATE")
		if err != nil {
			return "", err
		}

		n.goprivate = &patterns
	}

	return *n.goprivate, nil
}

// GoRoot returns the GOROOT of the toolchain that the go command selects in dir.
func GoRoot(dir string) (string, error) { return goEnv(dir, "GOROOT") }

func goEnv(dir, name string) (string, error) {
	cmd := exec.Command("go", "env", name)
	cmd.Dir = dir

	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go env %s: %w", name, err)
	}

	return strings.TrimSpace(string(out)), nil
}
