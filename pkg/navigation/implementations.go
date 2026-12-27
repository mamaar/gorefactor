package navigation

import (
	"cmp"
	"context"
	gotypes "go/types"
	"slices"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/refactor"
)

// TypeItem is a named type in a type hierarchy.
type TypeItem struct {
	Name      string
	Package   string // "builtin" for error
	Interface bool
	At        Location // of its name
}

// relation finds the types on one side of named in v: refactor.Subtypes or Supertypes.
type relation func(v *analysis.View, named *gotypes.Named, method string) []refactor.Related

// typeQuery asks what is related to a type, or to one of its methods.
type typeQuery struct {
	named  *gotypes.Named
	method string
	own    *analysis.View // that checked named, or nil
	at     Location       // where that is declared, which is not an answer
}

// relative is a type related to the queried one, or its method if one was asked for.
type relative struct {
	item TypeItem
	at   Location // of the type, or of the method
}

// Implementations returns, for the interface named at offset of the file at
// path, the workspace types that satisfy it, and for any other type the
// interfaces it satisfies. At a method it returns their methods. It is
// ErrNoIdentifier when neither a type nor a method is named there.
func (s *Snapshot) Implementations(ctx context.Context, path string, offset int) ([]Location, error) {
	q, views, err := s.typeQueryAt(ctx, path, offset)
	if err != nil {
		return nil, err
	}

	find := supertypes
	if gotypes.IsInterface(q.named) {
		find = subtypes
	}

	found, err := s.n.relatives(ctx, views, q, find)
	if err != nil {
		return nil, err
	}

	out := make([]Location, len(found))
	for i, r := range found {
		out[i] = r.at
	}

	sortLocations(out)

	return slices.Compact(out), nil
}

// TypeAt returns the type named at offset of the file at path.
func (s *Snapshot) TypeAt(ctx context.Context, path string, offset int) (*TypeItem, error) {
	src, done, err := s.n.source(ctx, path)
	if err != nil {
		return nil, err
	}
	defer done()

	obj, err := src.objectAt(offset)
	if err != nil {
		return nil, err
	}

	name, ok := obj.(*gotypes.TypeName)
	if !ok {
		return nil, ErrNoIdentifier
	}

	at, err := s.n.objectLocation(src.view, name)
	if err != nil {
		return nil, err
	}

	item := typeItem(name, at)

	return &item, nil
}

// Subtypes returns the types that satisfy the interface named name at offset
// of the file at path, those of its package first.
func (s *Snapshot) Subtypes(ctx context.Context, path string, offset int, name string) ([]TypeItem, error) {
	return s.relatedTypes(ctx, path, offset, name, subtypes)
}

// Supertypes is Subtypes for the interfaces that the type satisfies.
func (s *Snapshot) Supertypes(ctx context.Context, path string, offset int, name string) ([]TypeItem, error) {
	return s.relatedTypes(ctx, path, offset, name, supertypes)
}

func (s *Snapshot) relatedTypes(ctx context.Context, path string, offset int, name string, find relation) ([]TypeItem, error) {
	q, views, err := s.hierarchyQuery(ctx, path, offset, name)
	if err != nil {
		return nil, err
	}

	found, err := s.n.relatives(ctx, views, q, find)
	if err != nil {
		return nil, err
	}

	own := typeItem(q.named.Obj(), Location{}).Package
	out := make([]TypeItem, len(found))

	for i, r := range found {
		out[i] = r.item
	}

	slices.SortFunc(out, func(a, b TypeItem) int {
		if (a.Package == own) != (b.Package == own) {
			if a.Package == own {
				return -1
			}

			return 1
		}

		return cmp.Or(cmp.Compare(a.Package, b.Package), cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.At.Path, b.At.Path), cmp.Compare(a.At.Offset, b.At.Offset))
	})

	return slices.Compact(out), nil
}

// hierarchyQuery is typeQueryAt, also for builtin.go, which no package includes.
func (s *Snapshot) hierarchyQuery(ctx context.Context, path string, offset int, name string) (typeQuery, []*analysis.View, error) {
	builtin, err := s.n.inBuiltin(path)
	if err != nil {
		return typeQuery{}, nil, err
	}

	if !builtin {
		return s.typeQueryAt(ctx, path, offset)
	}

	obj, ok := gotypes.Universe.Lookup(name).(*gotypes.TypeName)
	if !ok {
		return typeQuery{}, nil, ErrNoIdentifier
	}

	named, ok := obj.Type().(*gotypes.Named)
	if !ok {
		return typeQuery{}, nil, ErrNoIdentifier
	}

	views := make([]*analysis.View, len(s.n.modules))
	for i, m := range s.n.modules {
		views[i] = m.set.Primary()
	}

	return typeQuery{named: named}, views, nil
}

func (s *Snapshot) typeQueryAt(ctx context.Context, path string, offset int) (typeQuery, []*analysis.View, error) {
	n := s.n

	src, done, err := n.source(ctx, path)
	if err != nil {
		return typeQuery{}, nil, err
	}
	defer done()

	id, err := src.identAt(offset)
	if err != nil {
		return typeQuery{}, nil, err
	}

	// An embedded field stands for its type here.
	obj := src.info.Uses[id]
	if obj == nil {
		obj = src.info.Defs[id]
	}

	q := typeQuery{own: src.own()}

	var t gotypes.Type

	switch obj := obj.(type) {
	case *gotypes.TypeName:
		t = obj.Type()
	case *gotypes.Func:
		recv := obj.Signature().Recv()
		if recv == nil {
			return typeQuery{}, nil, ErrNoIdentifier
		}

		t, q.method = recv.Type(), obj.Name()
	default:
		return typeQuery{}, nil, ErrNoIdentifier
	}

	ptr, ok := gotypes.Unalias(t).(*gotypes.Pointer)
	if ok {
		t = ptr.Elem()
	}

	named, ok := gotypes.Unalias(t).(*gotypes.Named)
	if !ok {
		return typeQuery{}, nil, ErrNoIdentifier
	}

	q.named = named.Origin()

	q.at, err = n.objectLocation(src.view, obj)
	if err != nil {
		return typeQuery{}, nil, err
	}

	views, _ := n.views(src, path, path)

	return q, views, nil
}

// relatives searches each of views that knows the queried type.
func (n *Navigator) relatives(ctx context.Context, views []*analysis.View, q typeQuery, find relation) ([]relative, error) {
	// Every type satisfies one without methods.
	if gotypes.NewMethodSet(gotypes.NewPointer(q.named)).Len() == 0 && gotypes.NewMethodSet(q.named).Len() == 0 {
		return nil, nil
	}

	var out []relative

	for _, v := range views {
		named := q.named
		if v != q.own {
			named = typeIn(v, named)
		}

		if named == nil {
			continue
		}

		err := checkAll(ctx, v)
		if err != nil {
			return nil, err
		}

		for _, r := range find(v, named, q.method) {
			obj := gotypes.Object(r.Type)
			if q.method != "" {
				obj = r.Member
			}

			if obj == nil {
				continue
			}

			at, err := n.objectLocation(v, obj)
			if err != nil {
				return nil, err
			}

			if at != q.at {
				out = append(out, relative{item: typeItem(r.Type, at), at: at})
			}
		}
	}

	return out, nil
}

// typeIn returns v's own copy of named, or nil when v does not declare or
// import it at package level.
func typeIn(v *analysis.View, named *gotypes.Named) *gotypes.Named {
	obj := named.Obj()
	if obj.Pkg() == nil {
		return named
	}

	pkg := v.TypesPackage(obj.Pkg().Path())
	if pkg == nil {
		return nil
	}

	own := pkg.Scope().Lookup(obj.Name())
	if own == nil {
		return nil
	}

	found, _ := gotypes.Unalias(own.Type()).(*gotypes.Named)

	return found
}

// subtypes is refactor.Subtypes, with the language's error if it satisfies named.
func subtypes(v *analysis.View, named *gotypes.Named, method string) []refactor.Related {
	out := refactor.Subtypes(v, named, method)
	builtin := gotypes.Universe.Lookup("error").Type()

	iface, ok := named.Underlying().(*gotypes.Interface)
	if ok && named != builtin && gotypes.Implements(builtin, iface) {
		out = append(out, errorRelated(method))
	}

	return out
}

// supertypes is refactor.Supertypes, with the language's error if named satisfies it.
func supertypes(v *analysis.View, named *gotypes.Named, method string) []refactor.Related {
	out := refactor.Supertypes(v, named, method)
	builtin := gotypes.Universe.Lookup("error").Type()

	iface := builtin.Underlying().(*gotypes.Interface)
	if named != builtin && (gotypes.Implements(named, iface) || !gotypes.IsInterface(named) && gotypes.Implements(gotypes.NewPointer(named), iface)) {
		out = append(out, errorRelated(method))
	}

	return out
}

func errorRelated(method string) refactor.Related {
	name := gotypes.Universe.Lookup("error").(*gotypes.TypeName)
	r := refactor.Related{Type: name, External: true}

	only := name.Type().Underlying().(*gotypes.Interface).Method(0)
	if method == only.Name() {
		r.Member = only
	}

	return r
}

// inBuiltin reports whether path is builtin.go, which no package includes.
func (n *Navigator) inBuiltin(path string) (bool, error) {
	builtin, err := n.standardFile("builtin/builtin.go")

	return path == builtin, err
}

// objectLocation returns where obj, checked in v, is declared.
func (n *Navigator) objectLocation(v *analysis.View, obj gotypes.Object) (Location, error) {
	if isBuiltin(obj) {
		return n.builtin(obj)
	}

	f := v.Workspace.FileSet.File(obj.Pos())
	if f == nil {
		return Location{}, ErrNoIdentifier
	}

	offset := f.Offset(obj.Pos())

	return Location{Path: f.Name(), Offset: offset, End: offset + len(obj.Name())}, nil
}

// objectAt returns what the identifier at offset declares or, if nothing, names.
func (s *source) objectAt(offset int) (gotypes.Object, error) {
	id, err := s.identAt(offset)
	if err != nil {
		return nil, err
	}

	obj := s.info.ObjectOf(id)
	if obj == nil {
		return nil, ErrNoIdentifier
	}

	return obj, nil
}

func typeItem(name *gotypes.TypeName, at Location) TypeItem {
	item := TypeItem{Name: name.Name(), Package: "builtin", Interface: gotypes.IsInterface(name.Type()), At: at}
	if name.Pkg() != nil {
		item.Package = name.Pkg().Path()
	}

	return item
}
