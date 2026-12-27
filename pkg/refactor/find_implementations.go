package refactor

import (
	"cmp"
	"fmt"
	gotypes "go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// Implementation is a type that implements the queried interface, or an
// interface the queried type satisfies. With a method named, its position is
// that of the method.
type Implementation struct {
	Name    string
	Package string
	// File, Line and Column are empty for an interface outside the workspace.
	File   string
	Line   int
	Column int
	// PointerReceiver is set when only a pointer to the type satisfies the interface.
	PointerReceiver bool
	External        bool
	// Configs names the configurations that report it; empty when all do.
	Configs []string
}

// ImplementationsReport is the outcome of FindImplementationsAcrossConfigs.
type ImplementationsReport struct {
	Configs     []string // display names, primary first
	IsInterface bool
	// Found lists the implementing types when the queried type is an interface,
	// otherwise the interfaces it satisfies.
	Found []Implementation
	// Unchecked holds files of the directories involved that no configuration
	// type-checks: implementations in them are missing.
	Unchecked []analysis.UncheckedFile
}

// FindImplementationsAcrossConfigs finds, for the interface typeName, the
// workspace types that implement it and, for any other type, the interfaces it
// satisfies, under every build configuration covering the workspace. Interfaces
// outside the workspace are those the workspace imports or mentions. With
// method, the matching methods are reported instead of the types. Without pkg
// the type must be declared in one package; the first configuration that
// declares it fixes the package the others are searched in.
func (e *DefaultEngine) FindImplementationsAcrossConfigs(pkg, typeName, method string) (*ImplementationsReport, error) {
	run := &implementationsRun{
		pkg: pkg, typeName: typeName, method: method,
		found: make(map[string]*Implementation),
		dirs:  make(map[string]bool),
	}

	views, err := e.beginRun(run)
	if err != nil {
		return nil, fmt.Errorf("find implementations across configs: %w", err)
	}
	defer e.endRun(run)

	out := &ImplementationsReport{Configs: make([]string, len(views))}
	declared := false

	for i, v := range views {
		out.Configs[i] = v.Config.String()

		found, err := run.visit(v, out)
		if err != nil {
			return nil, viewError(views, v, err)
		}

		declared = declared || found
	}

	if !declared {
		return nil, fmt.Errorf("type %s not found", typeName)
	}

	for _, impl := range run.found {
		if len(impl.Configs) == len(views) {
			impl.Configs = nil
		}

		out.Found = append(out.Found, *impl)
	}

	slices.SortFunc(out.Found, func(a, b Implementation) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column),
			cmp.Compare(a.Package, b.Package), cmp.Compare(a.Name, b.Name))
	})
	out.Unchecked = analysis.UncheckedFiles(views, slices.Sorted(maps.Keys(run.dirs)))

	return out, nil
}

type implementationsRun struct {
	viewIndexes
	pkg, typeName, method string
	pkgPath               string // key of the package the first declaring view found
	found                 map[string]*Implementation
	dirs                  map[string]bool
}

// visit adds what v reports to the run and reports whether v declares the type.
func (r *implementationsRun) visit(v *analysis.View, out *ImplementationsReport) (bool, error) {
	defer r.planned(v, nil)

	r.indexOf(v) // waits for v to be type-checked, which the survey needs
	ws := v.Workspace

	named, pkgPath, err := r.lookup(ws)
	if err != nil {
		return false, err
	}

	if named == nil {
		return false, nil
	}

	r.pkgPath = pkgPath
	var related []Related

	iface, isIface := asInterfaceType(named)

	switch {
	case isIface:
		out.IsInterface = true

		if r.method != "" && interfaceMethodNamed(iface, r.method) == nil {
			return true, fmt.Errorf("interface %s has no method %s", r.typeName, r.method)
		}

		// Only the types are listed, not the interfaces that extend this one.
		related = slices.DeleteFunc(Subtypes(v, named, r.method), func(rel Related) bool {
			return gotypes.IsInterface(rel.Type.Type())
		})
	case r.method != "" && lookupMethod(named, r.method) == nil:
		return true, fmt.Errorf("type %s has no method %s", r.typeName, r.method)
	default:
		related = Supertypes(v, named, r.method)
	}

	r.dirs[filepath.Dir(ws.FileSet.Position(named.Obj().Pos()).Filename)] = true

	for _, rel := range related {
		impl := implementation(ws, rel, r.method)
		key := fmt.Sprintf("%s.%s|%s:%d:%d", impl.Package, impl.Name, impl.File, impl.Line, impl.Column)

		entry := r.found[key]
		if entry == nil {
			entry = &impl

			r.found[key] = entry
			if impl.File != "" {
				r.dirs[filepath.Dir(impl.File)] = true
			}
		}

		if !slices.Contains(entry.Configs, v.Config.String()) {
			entry.Configs = append(entry.Configs, v.Config.String())
		}
	}

	return true, nil
}

// lookup finds the type in ws: in the requested package, in the package the
// first declaring view settled on, or else in the only package declaring it.
// It returns the key of that package, and fails when several packages declare
// the type.
func (r *implementationsRun) lookup(ws *types.Workspace) (*gotypes.Named, string, error) {
	if r.pkg != "" {
		path := types.ResolvePackagePath(ws, r.pkg)
		return namedIn(ws.Packages[path], r.typeName), path, nil
	}
	// By declared type, as a type and its aliases are one. The package that
	// declares it is preferred, and a name that declares a type goes before one
	// that is only an alias.
	declared := make(map[analysis.ObjectID]string)
	aliased := make(map[analysis.ObjectID]string)

	for _, path := range slices.Sorted(maps.Keys(ws.Packages)) {
		if r.pkgPath != "" && path != r.pkgPath {
			continue
		}

		named := namedIn(ws.Packages[path], r.typeName)
		if named == nil {
			continue
		}

		found := declared
		if ws.Packages[path].TypesPkg.Scope().Lookup(r.typeName).(*gotypes.TypeName).IsAlias() {
			found = aliased
		}

		id := analysis.ObjectIDOf(named.Obj())
		declares := named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == ws.Packages[path].ImportPath

		if found[id] == "" || declares {
			found[id] = path
		}
	}

	if len(declared) == 0 {
		declared = aliased
	}

	paths := slices.Sorted(maps.Values(declared))

	switch len(paths) {
	case 0:
		return nil, "", nil
	case 1:
		return namedIn(ws.Packages[paths[0]], r.typeName), paths[0], nil
	}

	return nil, "", fmt.Errorf("type %s is declared in several packages, pass package: %s", r.typeName, strings.Join(paths, ", "))
}

// namedIn returns the named type that name stands for in pkg, the generic one
// of an alias of an instance.
func namedIn(pkg *types.Package, name string) *gotypes.Named {
	if pkg == nil || pkg.TypesPkg == nil {
		return nil
	}

	tn, ok := pkg.TypesPkg.Scope().Lookup(name).(*gotypes.TypeName)
	if !ok {
		return nil
	}

	named, ok := gotypes.Unalias(tn.Type()).(*gotypes.Named)
	if !ok {
		return nil
	}

	return named.Origin()
}

// Related is a type that satisfies a queried interface, or an interface the
// queried type satisfies.
type Related struct {
	Type *gotypes.TypeName
	// Member is the queried method as Type has it; nil without one.
	Member gotypes.Object
	// PointerReceiver is set when only a pointer to the type satisfies the interface.
	PointerReceiver bool
	External        bool // the interface is declared outside the workspace
}

// Subtypes returns the workspace types of v that satisfy the interface iface
// names, other interfaces among them, each with its method if one is named.
// The packages of v must be type-checked.
func Subtypes(v *analysis.View, iface *gotypes.Named, method string) []Related {
	return surveyInterfaces(v.Workspace).subtypes(iface, method)
}

// Supertypes returns the interfaces that t satisfies, of those v's workspace
// declares, mentions or imports, each with its method if one is named. The
// packages of v must be type-checked.
func Supertypes(v *analysis.View, t *gotypes.Named, method string) []Related {
	return surveyInterfaces(v.Workspace).supertypes(t, method)
}

// subtypes deduplicates what each checked copy of named finds by declaration.
func (s *ifaceSurvey) subtypes(named *gotypes.Named, method string) []Related {
	var out []Related
	self := analysis.ObjectIDOf(named.Obj())
	seen := make(map[analysis.ObjectID]bool)

	for _, view := range s.viewsOf(named) {
		iface, ok := asInterfaceType(view)
		if !ok {
			continue
		}

		collect := func(cand *gotypes.Named) {
			id := analysis.ObjectIDOf(cand.Obj())
			if id == self || seen[id] || !TypeImplements(cand, iface) {
				return
			}

			var member gotypes.Object
			if method != "" {
				member = memberOf(cand, method)
			}

			seen[id] = true

			out = append(out, Related{Type: cand.Obj(), Member: member, PointerReceiver: !implements(cand, iface)})
		}
		for _, impl := range s.impls {
			collect(impl)
		}

		for _, cand := range s.workspace {
			collect(cand.named)
		}
	}

	return out
}

// memberOf returns the method of t, an interface's own or one in the method set.
func memberOf(t *gotypes.Named, method string) gotypes.Object {
	iface, ok := asInterfaceType(t)
	if ok {
		m := interfaceMethodNamed(iface, method)
		if m != nil {
			return m
		}

		return nil
	}

	m := lookupMethod(t, method)
	if m != nil {
		return m
	}

	return nil
}

func (s *ifaceSurvey) supertypes(named *gotypes.Named, method string) []Related {
	var out []Related
	self := analysis.ObjectIDOf(named.Obj())
	seen := make(map[analysis.ObjectID]bool)

	collect := func(view gotypes.Type, cands []ifaceCandidate, external bool) {
		for _, cand := range cands {
			id := analysis.ObjectIDOf(cand.named.Obj())
			if id == self || seen[id] || cand.iface.NumMethods() == 0 || !TypeImplements(view, cand.iface) {
				continue
			}

			var member gotypes.Object

			if method != "" {
				m := interfaceMethodNamed(cand.iface, method)
				if m == nil {
					continue
				}

				member = m
			}

			seen[id] = true

			out = append(out, Related{Type: cand.named.Obj(), Member: member, PointerReceiver: !implements(view, cand.iface), External: external})
		}
	}
	for _, view := range s.viewsOf(named) {
		collect(view, s.workspace, false)
		collect(view, s.external, true)
	}

	return out
}

// implementation describes r, located by its method if one was asked for.
func implementation(ws *types.Workspace, r Related, method string) Implementation {
	impl := Implementation{Name: r.Type.Name(), PointerReceiver: r.PointerReceiver, External: r.External}
	if r.Type.Pkg() != nil {
		impl.Package = r.Type.Pkg().Path()
	}

	where := gotypes.Object(r.Type)
	if method != "" {
		where = r.Member
	}

	if !r.External && where != nil {
		p := ws.FileSet.Position(where.Pos())
		impl.File, impl.Line, impl.Column = p.Filename, p.Line, p.Column
	}

	return impl
}
