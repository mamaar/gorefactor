package analysis

import (
	"cmp"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"reflect"
	"regexp"
	"slices"

	"github.com/mamaar/gorefactor/pkg/types"
)

// ImplicitUse is a place that uses a declaration without naming it: a value
// known only at run time enters a constant's type, a conversion to an interface
// needs a method, or a go:embed directive takes in the source.
type ImplicitUse struct {
	Pos    token.Pos
	File   *types.File
	Reason string
}

// RuntimeValues records where non-test code gives the defined basic types of a
// workspace values known only at run time, which may equal a constant no code names.
type RuntimeValues struct {
	sites     map[token.Pos][]ImplicitUse // by position of the type's name
	constType map[token.Pos]token.Pos     // a constant's name to its type's
}

// Sites returns where a run-time value may equal the constant declared at pos.
// It is empty for anything but a constant of a defined type of the workspace.
func (r *RuntimeValues) Sites(pos token.Pos) []ImplicitUse {
	typ, ok := r.constType[pos]
	if !ok {
		return nil
	}

	return r.sites[typ]
}

// CollectRuntimeValues finds the non-constant conversions to a defined type and
// the pointers handed over as an empty interface, which decoders fill by reflection.
// Type arguments are followed into the generic code that does either, and an
// explicit one to a function from outside the workspace counts as decoded.
//
// Ceiling: any such pointer counts, whether the callee decodes or only reads.
func CollectRuntimeValues(ws *types.Workspace) *RuntimeValues {
	return collectConversions(ws, nil, TemplateNames(ws)).runtimeValues()
}

// typeEntry is a type that run-time values enter at a site.
type typeEntry struct {
	typ  gotypes.Type
	site ImplicitUse
}

// typeArgument is a type argument given for a type parameter.
type typeArgument struct {
	param *gotypes.TypeParam
	arg   gotypes.Type
	at    token.Pos
	file  *types.File
	// instance holds the arguments of the whole instantiation, which the
	// constraint of param may name.
	instance map[*gotypes.TypeParam]gotypes.Type
}

func (b *conversionCollector) enter(t gotypes.Type, reason string) {
	b.entries = append(b.entries, typeEntry{t, ImplicitUse{Pos: b.at, File: b.file, Reason: reason}})
}

const (
	convertedReason = "a value known only at run time is converted to the constant's type here"
	decodedReason   = "a value of the constant's type may be decoded at run time here"
)

// convertValue records a conversion of arg to the type dst.
func (b *conversionCollector) convertValue(arg ast.Expr, dst gotypes.Type) {
	tv := b.info.Types[arg]
	if tv.Value == nil && tv.Type != nil && !gotypes.Identical(tv.Type, dst) {
		b.enter(dst, convertedReason)
	}
}

// outsideTypeArguments records the explicit type arguments of a function from
// outside the workspace, whose body cannot be followed.
func (b *conversionCollector) outsideTypeArguments(fun ast.Expr, args []ast.Expr) {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return
	}

	callee, ok := b.info.Uses[sel.Sel].(*gotypes.Func)
	if !ok || callee.Pkg() == nil || b.inWorkspace[callee.Pkg().Path()] {
		return
	}

	for _, arg := range args {
		b.enter(b.info.TypeOf(arg), decodedReason)
	}
}

// instantiated records the type arguments id is instantiated with.
func (b *conversionCollector) instantiated(id *ast.Ident) {
	inst, ok := b.info.Instances[id]
	if !ok {
		return
	}

	var params *gotypes.TypeParamList

	switch t := b.info.Uses[id].Type().(type) {
	case *gotypes.Signature:
		params = t.TypeParams()
	case *gotypes.Named:
		params = t.TypeParams()
	case *gotypes.Alias:
		params = t.TypeParams()
	}

	instance := make(map[*gotypes.TypeParam]gotypes.Type)

	for i := range min(params.Len(), inst.TypeArgs.Len()) {
		instance[params.At(i)] = inst.TypeArgs.At(i)
		b.typeArgs = append(b.typeArgs, typeArgument{params.At(i), inst.TypeArgs.At(i), b.at, b.file, instance})
	}
}

// linkReceiver notes which type parameters of its receiver's type those that
// the method fn declares stand for.
func (b *conversionCollector) linkReceiver(fn *ast.FuncDecl) {
	obj, ok := b.info.Defs[fn.Name].(*gotypes.Func)
	if !ok {
		return
	}

	sig := obj.Signature()
	if sig.RecvTypeParams().Len() == 0 {
		return
	}

	recv := gotypes.Unalias(sig.Recv().Type())

	ptr, ok := recv.(*gotypes.Pointer)
	if ok {
		recv = gotypes.Unalias(ptr.Elem())
	}

	named, ok := recv.(*gotypes.Named)
	if !ok {
		return
	}

	for i := range sig.RecvTypeParams().Len() {
		b.recvParams[sig.RecvTypeParams().At(i)] = named.Origin().TypeParams().At(i)
	}
}

// runtimeValues turns what was collected into sites per type.
func (b *conversionCollector) runtimeValues() *RuntimeValues {
	work := b.entries

	for _, c := range b.convs {
		ptr, ok := underlying(c.src).(*gotypes.Pointer)
		if ok && c.dst.Underlying().(*gotypes.Interface).NumMethods() == 0 {
			work = append(work, typeEntry{ptr.Elem(), ImplicitUse{Pos: c.at, File: c.file, Reason: decodedReason}})
		}
	}

	argsOf := make(map[*gotypes.TypeParam][]gotypes.Type)
	for _, a := range b.typeArgs {
		argsOf[a.param] = append(argsOf[a.param], a.arg)
	}

	type entered struct {
		target any // the position of a type's name, or a type parameter
		at     token.Pos
	}

	r := &RuntimeValues{sites: make(map[token.Pos][]ImplicitUse), constType: b.constantTypes()}
	seen := make(map[entered]bool)
	holds := make(map[gotypes.Type]*heldTypes)

	for len(work) > 0 {
		e := work[len(work)-1]
		work = work[:len(work)-1]

		held := holds[e.typ]
		if held == nil {
			held = heldTypesOf(e.typ)
			holds[e.typ] = held
		}

		for _, typ := range held.defined {
			key := entered{typ, e.site.Pos}
			if !seen[key] {
				seen[key] = true

				r.sites[typ] = append(r.sites[typ], e.site)
			}
		}

		for _, param := range held.params {
			declared, ok := b.recvParams[param]
			if ok {
				param = declared
			}

			key := entered{param, e.site.Pos}
			if seen[key] {
				continue
			}

			seen[key] = true

			for _, arg := range argsOf[param] {
				work = append(work, typeEntry{arg, e.site})
			}
		}
	}

	for _, sites := range r.sites {
		slices.SortFunc(sites, compareSites)
	}

	return r
}

// compareSites orders sites the same way in every run, conversions before the
// less certain decodings.
func compareSites(a, b ImplicitUse) int {
	return cmp.Or(cmp.Compare(certainty(b), certainty(a)), cmp.Compare(a.File.Path, b.File.Path), cmp.Compare(a.Pos, b.Pos))
}

func certainty(s ImplicitUse) int {
	if s.Reason == convertedReason {
		return 1
	}

	return 0
}

// constantTypes maps each package-level constant whose type the workspace
// defines to that type, both by the position of their names.
func (b *conversionCollector) constantTypes() map[token.Pos]token.Pos {
	out := make(map[token.Pos]token.Pos)

	for _, pkg := range b.ws.Packages {
		if pkg.TypesPkg == nil {
			continue
		}

		scope := pkg.TypesPkg.Scope()
		for _, name := range scope.Names() {
			c, ok := scope.Lookup(name).(*gotypes.Const)
			if !ok {
				continue
			}

			named, ok := gotypes.Unalias(c.Type()).(*gotypes.Named)
			if ok && named.Obj().Pkg() != nil && b.inWorkspace[named.Obj().Pkg().Path()] {
				out[c.Pos()] = named.Obj().Pos()
			}
		}
	}

	return out
}

// heldTypes are the defined basic types, by the position of their names, and
// the type parameters that a decoder filling a type can set.
type heldTypes struct {
	defined []token.Pos
	params  []*gotypes.TypeParam
	seen    map[gotypes.Type]bool
}

func heldTypesOf(t gotypes.Type) *heldTypes {
	h := &heldTypes{seen: make(map[gotypes.Type]bool)}
	h.add(t)

	return h
}

func (h *heldTypes) add(t gotypes.Type) {
	t = gotypes.Unalias(t)
	if h.seen[t] {
		return
	}

	h.seen[t] = true

	param, ok := t.(*gotypes.TypeParam)
	if ok {
		h.params = append(h.params, param)
		return
	}

	switch u := t.Underlying().(type) {
	case *gotypes.Basic:
		named, ok := t.(*gotypes.Named)
		if ok {
			h.defined = append(h.defined, named.Obj().Pos())
		}
	case *gotypes.Pointer:
		h.add(u.Elem())
	case *gotypes.Slice:
		h.add(u.Elem())
	case *gotypes.Array:
		h.add(u.Elem())
	case *gotypes.Map:
		h.add(u.Key())
		h.add(u.Elem())
	case *gotypes.Struct:
		for i := range u.NumFields() {
			f := u.Field(i)
			if (f.Exported() || f.Embedded()) && !ignoredByTag(u.Tag(i)) {
				h.add(f.Type())
			}
		}
	}
}

var tagKey = regexp.MustCompile(`(\w+):"`)

// ignoredByTag reports whether every key of a struct tag tells its decoder to
// skip the field.
func ignoredByTag(tag string) bool {
	keys := tagKey.FindAllStringSubmatch(tag, -1)
	for _, key := range keys {
		if reflect.StructTag(tag).Get(key[1]) != "-" {
			return false
		}
	}

	return len(keys) > 0
}
