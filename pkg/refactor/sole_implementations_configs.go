package refactor

import (
	"cmp"
	"fmt"
	gotypes "go/types"
	"maps"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// SoleImplementationFinding is an interface with one implementation, declared in
// the same package.
type SoleImplementationFinding struct {
	Interface      string
	Implementation string // T or *T
	Package        string // import path of both
	// Consumers are the import paths of the other packages that mention the
	// interface.
	Consumers []string
	// Movable is set when a single other package mentions the interface, which
	// could then declare it under the same name.
	Movable bool
	File    string
	Line    int
	Column  int
}

// SoleImplementationsAcrossConfigs finds the hand-written, non-generic interfaces
// with methods that exactly one type implements, in the interface's own package.
// Types in test files count as implementations, and so do the exported types of
// the packages the workspace imports. An interface nothing mentions is left out.
func (e *DefaultEngine) SoleImplementationsAcrossConfigs() ([]SoleImplementationFinding, error) {
	run := &soleImplementationsRun{decls: make(map[types.SymbolKey]*interfaceUse)}

	views, err := e.beginRun(run)
	if err != nil {
		return nil, fmt.Errorf("sole implementations across configs: %w", err)
	}
	defer e.endRun(run)

	for _, v := range views {
		run.visit(v)
	}

	return run.report(views), nil
}

// interfaceUse is who implements and who mentions one interface.
type interfaceUse struct {
	SoleImplementationFinding
	impls     map[types.SymbolKey]string // to T or *T
	external  bool                       // a type outside the workspace implements it
	consumers map[string]bool
	ownUses   int
	sealed    bool // it has an unexported method
}

type soleImplementationsRun struct {
	viewIndexes
	decls map[types.SymbolKey]*interfaceUse
}

func (r *soleImplementationsRun) visit(v *analysis.View) {
	idx := r.indexOf(v)
	survey := surveyInterfaces(v.Workspace)
	external := externalTypes(v.Workspace)

	for _, c := range survey.workspace {
		if c.named == nil || c.named.TypeParams().Len() > 0 || c.iface.NumMethods() == 0 || !c.iface.IsMethodSet() {
			continue
		}

		key, ok := types.SymbolKeyOf(c.named.Obj())
		if !ok {
			continue
		}

		sym := symbolForKey(v.Workspace, key)
		if sym == nil || isGeneratedIn(v.Workspace, sym) {
			continue
		}

		use := r.decls[key]
		if use == nil {
			use = &interfaceUse{impls: make(map[types.SymbolKey]string), consumers: make(map[string]bool)}
			use.Interface, use.Package = key.Name, key.PkgPath
			use.File, use.Line, use.Column = sym.File, sym.Line, sym.Column
			r.decls[key] = use
		}

		use.addImplementations(c.iface, survey.impls)
		use.external = use.external || slices.ContainsFunc(external, func(t *gotypes.Named) bool { return typeMayImplement(t, c.iface) })
		use.addMentions(idx, c.named.Obj())
	}

	r.planned(v, nil)
}

func isGeneratedIn(ws *types.Workspace, sym *types.Symbol) bool {
	file, _, err := ws.FindFile(sym.File)
	return err == nil && file.Generated
}

// externalTypes returns the exported types of the packages outside ws that its
// packages import.
func externalTypes(ws *types.Workspace) []*gotypes.Named {
	inWorkspace := workspacePkgPredicate(ws)
	seen := make(map[*gotypes.Package]bool)

	var out []*gotypes.Named

	for _, pkg := range ws.Packages {
		if pkg.TypesPkg == nil {
			continue
		}

		for _, imp := range pkg.TypesPkg.Imports() {
			if seen[imp] || inWorkspace(imp) {
				continue
			}

			seen[imp] = true

			for _, t := range exportedTypes(imp) {
				named, ok := t.(*gotypes.Named)
				if ok && !gotypes.IsInterface(named) {
					out = append(out, named)
				}
			}
		}
	}

	return out
}

func (u *interfaceUse) addImplementations(iface *gotypes.Interface, impls []*gotypes.Named) {
	for m := range iface.Methods() {
		u.sealed = u.sealed || !m.Exported()
	}

	for _, t := range impls {
		key, ok := types.SymbolKeyOf(t.Obj())
		if !ok {
			continue
		}

		switch {
		case t.TypeParams().Len() > 0:
			if hasMethodNames(t, iface) {
				u.impls[key] = t.Obj().Name()
			}
		case gotypes.Implements(t, iface):
			u.impls[key] = t.Obj().Name()
		case typeMayImplement(t, iface):
			u.impls[key] = "*" + t.Obj().Name()
		}
	}
}

// hasMethodNames reports whether an instance of the generic t may implement
// iface.
func hasMethodNames(t *gotypes.Named, iface *gotypes.Interface) bool {
	for m := range iface.Methods() {
		obj, _, _ := gotypes.LookupFieldOrMethod(t, true, m.Pkg(), m.Name())

		_, ok := obj.(*gotypes.Func)
		if !ok {
			return false
		}
	}

	return true
}

// addMentions notes the packages that mention the interface obj. Only the index
// entries of the declaring package's own object count, so a copy of obj adds
// nothing.
func (u *interfaceUse) addMentions(idx *analysis.ReferenceIndex, obj gotypes.Object) {
	for _, use := range usesOf(idx, obj) {
		if use.Pkg.ImportPath == u.Package {
			u.ownUses++
		} else {
			u.consumers[use.Pkg.ImportPath] = true
		}
	}
}

// usesOf returns every use of obj, called or not.
func usesOf(idx *analysis.ReferenceIndex, obj gotypes.Object) []analysis.ValueUse {
	uses := idx.NonCallUsesOf(obj)

	for _, site := range idx.CallSitesOf(obj) {
		uses = append(uses, analysis.ValueUse{File: site.File, Pkg: site.Pkg, Pos: site.Call.Pos(), Cursor: site.Cursor})
	}

	return uses
}

func (r *soleImplementationsRun) report(views []*analysis.View) []SoleImplementationFinding {
	var out []SoleImplementationFinding

	for _, u := range r.decls {
		if len(u.impls) != 1 || u.external || u.ownUses+len(u.consumers) == 0 {
			continue
		}

		for key, name := range u.impls {
			if key.PkgPath != u.Package {
				continue
			}

			u.Implementation = name
			u.Consumers = slices.Sorted(maps.Keys(u.consumers))
			u.Movable = u.ownUses == 0 && len(u.Consumers) == 1 && !u.sealed && !declaredInAny(views, u.Consumers[0], u.Interface)
			out = append(out, u.SoleImplementationFinding)
		}
	}

	slices.SortFunc(out, func(a, b SoleImplementationFinding) int {
		return cmp.Or(strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
	})

	return out
}

// declaredInAny reports whether the package at importPath declares name under
// any of views.
func declaredInAny(views []*analysis.View, importPath, name string) bool {
	return slices.ContainsFunc(views, func(v *analysis.View) bool {
		return symbolForKey(v.Workspace, types.SymbolKey{PkgPath: importPath, Name: name}) != nil
	})
}
