package navigation

import (
	"fmt"
	gotypes "go/types"
	"slices"
	"strings"
)

// funcLiteral adds a literal for a wanted function, when its types can be
// written here, with the import that takes if it takes one.
func (c *checked) funcLiteral(want gotypes.Type) error {
	sig, ok := want.Underlying().(*gotypes.Signature)
	if !ok {
		return nil
	}

	w := &writer{c: c, at: c.pkg.Scope().Innermost(c.pos)}
	if w.at == nil {
		w.at = c.pkg.Scope()
	}

	if !w.can(sig) || len(w.missing) > 1 {
		return nil
	}

	text := "func" + strings.TrimPrefix(gotypes.TypeString(sig, c.qualifier()), "func") + " {}"
	found := candidate{
		Kind: LiteralCompletion, Label: text, Text: text, Snippet: escaped(strings.TrimSuffix(text, "}")) + "$0}",
		fit: fitsExactly, distance: ofLiteral,
	}

	for _, p := range w.missing {
		add, ok, err := c.importOf(p)
		if err != nil || !ok {
			return err
		}

		found.Import = add
	}

	c.add("func", found)

	return nil
}

// importOf returns the insertion that imports p, or false when the file cannot.
func (c *checked) importOf(p *gotypes.Package) (*Insertion, bool, error) {
	scope, err := c.importable()
	if err != nil {
		return nil, false, fmt.Errorf("import of %s: %w", p.Path(), err)
	}

	listed, ok := scope.Lookup(p.Path())
	if !ok || !c.external() && scope.Imports(listed) {
		return nil, false, nil
	}

	add, ok := c.importing(p.Path(), p.Name())

	return add, ok, nil
}

// writer says whether types can be written at the marker.
type writer struct {
	c       *checked
	at      *gotypes.Scope
	missing []*gotypes.Package // to be imported first
}

func (w *writer) can(t gotypes.Type) bool {
	switch t := t.(type) {
	case *gotypes.Basic:
		return t.Kind() != gotypes.UnsafePointer
	case *gotypes.Pointer:
		return w.can(t.Elem())
	case *gotypes.Slice:
		return w.can(t.Elem())
	case *gotypes.Array:
		return w.can(t.Elem())
	case *gotypes.Chan:
		return w.can(t.Elem())
	case *gotypes.Map:
		return w.can(t.Key()) && w.can(t.Elem())
	case *gotypes.Signature:
		return w.canAll(t.Params()) && w.canAll(t.Results())
	case *gotypes.Named:
		return w.named(t.Obj(), t.TypeArgs())
	case *gotypes.Alias:
		return w.named(t.Obj(), t.TypeArgs())
	case *gotypes.TypeParam:
		return w.named(t.Obj(), nil)
	case *gotypes.Struct:
		for f := range t.Fields() {
			// Another package's unexported field makes another type.
			if !f.Exported() && f.Pkg() != w.c.pkg || !w.can(f.Type()) {
				return false
			}
		}
	case *gotypes.Interface:
		for m := range t.ExplicitMethods() {
			if !m.Exported() && m.Pkg() != w.c.pkg || !w.can(m.Type()) {
				return false
			}
		}

		for e := range t.EmbeddedTypes() {
			if !w.can(e) {
				return false
			}
		}
	}

	return true
}

func (w *writer) canAll(vars *gotypes.Tuple) bool {
	for v := range vars.Variables() {
		if !w.can(v.Type()) {
			return false
		}
	}

	return true
}

// named reports whether the name of obj, qualified as it is written, means it.
func (w *writer) named(obj *gotypes.TypeName, args *gotypes.TypeList) bool {
	for arg := range args.Types() {
		if !w.can(arg) {
			return false
		}
	}

	p := obj.Pkg()
	if p != nil && p != w.c.pkg {
		if !obj.Exported() {
			return false
		}

		qualifier := w.c.qualifier()(p)
		if qualifier != "" {
			return w.qualifies(qualifier, p)
		}
	}

	_, found := w.at.LookupParent(obj.Name(), w.c.pos)

	return found == obj
}

// qualifies reports whether name stands for p, or can be made to by an import.
func (w *writer) qualifies(name string, p *gotypes.Package) bool {
	_, found := w.at.LookupParent(name, w.c.pos)
	if found == nil {
		if !slices.Contains(w.missing, p) {
			w.missing = append(w.missing, p)
		}

		return true
	}

	imported, ok := found.(*gotypes.PkgName)

	return ok && imported.Imported().Path() == p.Path()
}
