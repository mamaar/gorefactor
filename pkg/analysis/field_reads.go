package analysis

import (
	"cmp"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"maps"
	"slices"

	"github.com/mamaar/gorefactor/pkg/types"
)

const (
	reflectedField = "a value that holds the field is converted to an empty interface or given to generic code here, which may read it by reflection"
	comparedField  = "values that hold the field are compared or used as a map key here"
)

// ImplicitFieldReads returns, by the position of a struct field's name, a place
// that may read the field without naming it: a comparison or map key, or, in
// non-test code, a conversion to an empty interface or a type argument.
//
// Ceiling: a struct behind an interface with methods is not followed into a
// comparison of two such interfaces; one with Error or String is not followed
// into a conversion to an empty interface.
func ImplicitFieldReads(ws *types.Workspace) map[token.Pos]ImplicitUse {
	r := &fieldReads{
		convs:     collectConversions(ws, nil, TemplateNames(ws)),
		reads:     make(map[token.Pos]ImplicitUse),
		reflected: make(map[gotypes.Type]bool),
		compared:  make(map[gotypes.Type]bool),
	}

	for _, c := range r.convs.convs {
		_, isParam := gotypes.Unalias(c.dst).(*gotypes.TypeParam)
		if !isParam && c.dst.Underlying().(*gotypes.Interface).NumMethods() == 0 && !formattedByMethod(c.src) {
			r.reflect(c.src, ImplicitUse{Pos: c.at, File: c.file, Reason: reflectedField})
		}
	}

	slices.SortStableFunc(r.convs.typeArgs, func(a, b typeArgument) int {
		return cmp.Or(cmp.Compare(a.file.Path, b.file.Path), cmp.Compare(a.at, b.at))
	})

	for _, a := range r.convs.typeArgs {
		if a.param.Constraint().Underlying().(*gotypes.Interface).IsComparable() {
			r.compare(a.arg, ImplicitUse{Pos: a.at, File: a.file, Reason: comparedField})
		}

		if !readsNoFields[a.param.Obj().Pkg().Path()] {
			r.reflect(a.arg, ImplicitUse{Pos: a.at, File: a.file, Reason: reflectedField})
		}
	}

	for _, key := range slices.Sorted(maps.Keys(ws.Packages)) {
		pkg := ws.Packages[key]
		if pkg.TypesInfo == nil {
			continue
		}

		for _, file := range pkg.Files {
			r.comparisons(file, pkg.TypesInfo)
		}

		for _, file := range pkg.TestFiles {
			info := pkg.TypesInfo
			if pkg.ExternalTestTypesInfo != nil && file.AST != nil && file.AST.Name.Name != pkg.Name {
				info = pkg.ExternalTestTypesInfo
			}

			r.comparisons(file, info)
		}
	}

	return r.reads
}

// formattedByMethod reports whether t is an interface that has Error or String:
// fmt calls that method instead of reading the fields of the value inside.
// Ceiling: such a value given to json or reflect.DeepEqual is not seen.
func formattedByMethod(t gotypes.Type) bool {
	if !gotypes.IsInterface(t) {
		return false
	}

	return gotypes.Implements(t, errorInterface) || gotypes.Implements(t, stringerInterface)
}

var (
	errorInterface    = gotypes.Universe.Lookup("error").Type().Underlying().(*gotypes.Interface)
	stringerInterface = gotypes.NewInterfaceType([]*gotypes.Func{
		gotypes.NewFunc(token.NoPos, nil, "String", gotypes.NewSignatureType(nil, nil, nil, nil, gotypes.NewTuple(gotypes.NewVar(token.NoPos, nil, "", gotypes.Typ[gotypes.String])), false)),
	}, nil).Complete()
)

// readsNoFields holds the standard packages whose generic code uses no reflection.
var readsNoFields = map[string]bool{"cmp": true, "iter": true, "maps": true, "slices": true, "sync": true, "sync/atomic": true}

type fieldReads struct {
	convs     *conversionCollector
	reads     map[token.Pos]ImplicitUse
	reflected map[gotypes.Type]bool // types already followed
	compared  map[gotypes.Type]bool
}

func (r *fieldReads) add(f *gotypes.Var, use ImplicitUse) {
	_, ok := r.reads[f.Pos()]
	if !ok {
		r.reads[f.Pos()] = use
	}
}

// reflect records use for the fields reflection reaches from a value of type t.
func (r *fieldReads) reflect(t gotypes.Type, use ImplicitUse) {
	if r.reflected[t] {
		return
	}

	r.reflected[t] = true

	switch u := t.Underlying().(type) {
	case *gotypes.Struct:
		for f := range u.Fields() {
			r.add(f, use)
			r.reflect(f.Type(), use)
		}
	case *gotypes.Map:
		r.reflect(u.Key(), use)
		r.reflect(u.Elem(), use)
	case *gotypes.Interface:
		for _, c := range r.convs.convs {
			if gotypes.Identical(c.dst, t) && !formattedByMethod(c.src) {
				r.reflect(c.src, use)
			}
		}
	case interface{ Elem() gotypes.Type }: // a pointer, slice, array or channel
		r.reflect(u.Elem(), use)
	}
}

// compare records use for the fields that a comparison of two values of type t reads.
func (r *fieldReads) compare(t gotypes.Type, use ImplicitUse) {
	if t == nil || r.compared[t] {
		return
	}

	r.compared[t] = true

	switch u := t.Underlying().(type) {
	case *gotypes.Struct:
		for f := range u.Fields() {
			r.add(f, use)
			r.compare(f.Type(), use)
		}
	case *gotypes.Array:
		r.compare(u.Elem(), use)
	}
}

// comparisons records the comparisons and map types written in file.
func (r *fieldReads) comparisons(file *types.File, info *gotypes.Info) {
	if file.AST == nil {
		return
	}

	ast.Inspect(file.AST, func(n ast.Node) bool {
		var operands []ast.Expr

		switch n := n.(type) {
		case *ast.MapType:
			operands = []ast.Expr{n.Key}
		case *ast.BinaryExpr:
			if n.Op == token.EQL || n.Op == token.NEQ {
				operands = []ast.Expr{n.X, n.Y}
			}
		case *ast.SwitchStmt:
			if n.Tag != nil {
				operands = []ast.Expr{n.Tag}
			}
		}

		for _, e := range operands {
			r.compare(info.TypeOf(e), ImplicitUse{Pos: n.Pos(), File: file, Reason: comparedField})
		}

		return true
	})
}
