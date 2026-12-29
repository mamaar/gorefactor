package refactor

import (
	gotypes "go/types"
	"maps"
	"slices"
	"strconv"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// InterfaceName names an interface by the import path of its package, which is
// empty for a predeclared one.
type InterfaceName struct{ Package, Name string }

// InterfacesToImplement returns the interfaces that ImplementInterface could
// give the type named typeName, of the package in the folder dir, methods for:
// those of the workspace, of the packages its module imports directly, and
// error, which it lacks a method of and whose methods it can declare.
func (e *DefaultEngine) InterfacesToImplement(ws *types.Workspace, dir, typeName string) ([]InterfaceName, error) {
	g := e.generator(ws)
	g.parser.EnsureAllTypeChecked(ws)

	named := namedIn(ws.Packages[dir], typeName)
	if named == nil {
		return nil, refuseGenerating("type %s not found", typeName)
	}

	if gotypes.IsInterface(named) {
		return nil, refuseGenerating("%s is an interface, which has no method bodies", typeName)
	}

	pkg, file, err := g.declaredIn(named.Obj())
	if err != nil {
		return nil, err
	}

	own := packagePathToImportPath(ws, pkg.Path)
	imports := g.importsOf(pkg, file)
	candidates := map[string]*gotypes.Package{}
	module := analysis.GoModFile(pkg.Path)

	for path, other := range ws.Packages {
		if other.TypesPkg != nil {
			candidates[packagePathToImportPath(ws, path)] = other.TypesPkg
		}

		if analysis.GoModFile(path) != module {
			continue
		}

		for _, f := range packageAllFiles(other) {
			for _, spec := range f.AST.Imports {
				p, err := strconv.Unquote(spec.Path.Value)
				if err != nil || p == "C" || candidates[p] != nil {
					continue
				}

				// One that is not found offers nothing.
				imported, err := g.packageAt(p)
				if err == nil {
					candidates[p] = imported
				}
			}
		}
	}

	var out []InterfaceName

	if lacksMethodsOf(named, gotypes.Universe.Lookup("error").Type(), imports, own) {
		out = append(out, InterfaceName{Name: "error"})
	}

	for _, p := range slices.Sorted(maps.Keys(candidates)) {
		candidate := candidates[p]
		if p != own && (candidate.Name() == "main" || !mayImport(own, p)) {
			continue
		}

		for _, name := range candidate.Scope().Names() {
			found, ok := candidate.Scope().Lookup(name).(*gotypes.TypeName)
			if !ok || found.IsAlias() || !found.Exported() && p != own {
				continue
			}

			want := found.Type()

			// A generic one is given the type parameters of the type.
			if generic, ok := want.(*gotypes.Named); ok && generic.TypeParams().Len() > 0 {
				var args []gotypes.Type
				for param := range named.TypeParams().TypeParams() {
					args = append(args, param)
				}

				if len(args) != generic.TypeParams().Len() {
					continue
				}

				want, err = gotypes.Instantiate(nil, generic, args, true)
				if err != nil {
					continue
				}
			}

			if lacksMethodsOf(named, want, imports, own) {
				out = append(out, InterfaceName{Package: p, Name: name})
			}
		}
	}

	return out, nil
}

// lacksMethodsOf reports whether named, of the package at own, lacks a method
// of the interface want and can be given all it lacks.
func lacksMethodsOf(named *gotypes.Named, want gotypes.Type, imports *interfaceImports, own string) bool {
	iface, ok := want.Underlying().(*gotypes.Interface)
	if !ok || !iface.IsMethodSet() {
		return false
	}

	lacks := false

	for m := range iface.Methods() {
		had, _, _ := gotypes.LookupFieldOrMethod(gotypes.NewPointer(named), true, m.Pkg(), m.Name())
		fn, isMethod := had.(*gotypes.Func)

		switch {
		case had == nil:
			if !m.Exported() && m.Pkg().Path() != own || nameable(m.Signature(), imports) != nil {
				return false
			}

			lacks = true
		case !isMethod || !gotypes.Identical(fn.Type(), m.Type()):
			return false
		}
	}

	return lacks
}
