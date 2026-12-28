package semantics

import (
	"cmp"
	"fmt"
	gotypes "go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// FieldQuery names a struct type of the workspace.
type FieldQuery struct {
	Type    string // its name
	Package string // import path declaring it; empty for any
	Field   string // of the type, empty for all
}

// FieldUsage tells which fields of a struct type are used by the functions
// that are given one.
type FieldUsage struct {
	Type   string       `json:"type"`
	Fields []FieldCount `json:"fields"`
	// Holders holds the functions with a parameter or receiver of the type.
	Holders []FieldHolder `json:"holders"`
}

// FieldCount counts the functions that use a field themselves.
type FieldCount struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Readers int    `json:"readers"`
	Writers int    `json:"writers"`
	// Addressed counts those that take the address of the field.
	Addressed int `json:"addressed,omitempty"`
}

// FieldHolder is a parameter of the type, with the fields the function uses of
// it, its callees included.
type FieldHolder struct {
	Function string `json:"function"`
	Position
	Parameter string   `json:"parameter"`
	Read      []string `json:"read,omitempty"`
	Written   []string `json:"written,omitempty"`
	// Unknown is set when code not analysed is given the object, and may use
	// any field.
	Unknown bool `json:"unknown,omitempty"`
}

// structType finds the struct type q names.
func (p *Program) structType(q FieldQuery) (*gotypes.TypeName, *gotypes.Struct, error) {
	var found []*gotypes.TypeName

	seen := make(map[string]bool)

	for _, sp := range p.ssa.Prog.AllPackages() {
		path := sp.Pkg.Path()
		if !p.inside[path] || q.Package != "" && path != q.Package {
			continue
		}

		tn, ok := sp.Pkg.Scope().Lookup(q.Type).(*gotypes.TypeName)
		if ok && !seen[path] {
			seen[path] = true

			found = append(found, tn)
		}
	}

	switch len(found) {
	case 0:
		return nil, nil, notInWorkspace("type not found: %s", q.Type)
	case 1:
	default:
		var paths []string
		for _, tn := range found {
			paths = append(paths, tn.Pkg().Path())
		}

		slices.Sort(paths)

		return nil, nil, invalid("%s is ambiguous, pass one of the packages: %s", q.Type, strings.Join(paths, ", "))
	}

	st, ok := found[0].Type().Underlying().(*gotypes.Struct)
	if !ok {
		return nil, nil, invalid("%s is not a struct type", q.Type)
	}

	if q.Field == "" {
		return found[0], st, nil
	}

	for f := range st.Fields() {
		if f.Name() == q.Field {
			return found[0], st, nil
		}
	}

	return nil, nil, invalid("%s has no field %s", q.Type, q.Field)
}

// isType reports whether tn, of any copy of its package, is what want names.
func isType(tn, want *gotypes.TypeName) bool {
	return tn == want || tn != nil && tn.Name() == want.Name() && tn.Pkg() != nil && tn.Pkg().Path() == want.Pkg().Path() && tn.Parent() == tn.Pkg().Scope()
}

// ownField returns the field of the type a path goes through first.
func ownField(at *path, tn *gotypes.TypeName) string {
	for _, e := range at.elems() {
		if e.kind == elemField && isType(e.owner, tn) {
			return e.field.Name()
		}
	}

	return ""
}

// FieldUsage tells which fields of a struct type the functions given one use.
func (p *Program) FieldUsage(q FieldQuery) (*FieldUsage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	tn, st, err := p.structType(q)
	if err != nil {
		return nil, err
	}

	out := &FieldUsage{Type: typeName(tn.Type()), Holders: []FieldHolder{}}
	users := p.accessors(tn)

	for f := range st.Fields() {
		if q.Field == "" || f.Name() == q.Field {
			out.Fields = append(out.Fields, FieldCount{
				Name: f.Name(), Type: typeName(f.Type()), Readers: len(users[fieldOp{f.Name(), Read}]), Writers: len(users[fieldOp{f.Name(), Write}]), Addressed: len(users[fieldOp{f.Name(), opAddress}]),
			})
		}
	}

	type held struct {
		fn    *ssa.Function
		index int
	}

	var holders []held

	for _, fn := range p.funcs {
		if isWrapper(fn) || len(fn.Blocks) == 0 || !p.isInside(fn) {
			continue
		}

		for i, param := range fn.Params {
			named := namedOf(param.Type())
			if named != nil && isType(named.Obj(), tn) {
				holders = append(holders, held{fn, i})
			}
		}
	}

	fns := make([]*ssa.Function, 0, len(holders))
	for _, h := range holders {
		fns = append(fns, h.fn)
	}

	p.summarize(fns)

	byName := make(map[string]int)

	for _, h := range holders {
		name := p.ids[h.fn] + " " + paramName(h.fn, h.index)

		i, ok := byName[name]
		if !ok {
			i = len(out.Holders)
			byName[name] = i

			out.Holders = append(out.Holders, FieldHolder{Function: p.ids[h.fn], Position: p.position(h.fn.Pos()), Parameter: paramName(h.fn, h.index)})
		}

		out.Holders[i].use(p.summaries[h.fn], h.index, q.Field)
	}

	for i := range out.Holders {
		slices.Sort(out.Holders[i].Read)
		slices.Sort(out.Holders[i].Written)
	}

	if q.Field != "" {
		out.Holders = slices.DeleteFunc(out.Holders, func(h FieldHolder) bool { return h.Read == nil && h.Written == nil && !h.Unknown })
	}

	slices.SortFunc(out.Holders, func(a, b FieldHolder) int {
		return cmp.Or(cmp.Compare(a.Function, b.Function), cmp.Compare(a.Parameter, b.Parameter))
	})

	return out, nil
}

// use adds the fields sum uses of the parameter at index.
func (h *FieldHolder) use(sum *summary, index int, field string) {
	for _, e := range sum.effects {
		if e.loc.path == nil || e.loc.origin.kind != originParam || e.loc.origin.index != index {
			continue
		}

		elems := e.loc.path.elems()
		whole := len(elems) == 0 || elems[0].kind != elemField

		switch {
		case e.op == opUnknown && whole:
			h.Unknown = true
		case whole && e.op == Read && len(elems) == 1:
			// A copy; what is used of it counts.
		case whole || field != "" && elems[0].field.Name() != field:
		case e.op == Write && len(elems) == 1:
			h.Written = appendNew(h.Written, elems[0].field.Name())
		case e.op != opEscape:
			h.Read = appendNew(h.Read, elems[0].field.Name())
		}
	}
}

// opAddress is taking the address of a field, for anything but using it there.
const opAddress Op = "address"

type fieldOp struct {
	field string
	op    Op
}

// accessors returns the ids of the functions that use each field of tn
// themselves.
func (p *Program) accessors(tn *gotypes.TypeName) map[fieldOp]map[string]bool {
	users := make(map[fieldOp]map[string]bool)
	add := func(use fieldUse, op Op) {
		key := fieldOp{use.field, op}
		if users[key] == nil {
			users[key] = make(map[string]bool)
		}

		users[key][p.idFor(use.fn)] = true
	}

	for _, use := range p.fieldUses(tn) {
		field, ok := use.instr.(*ssa.FieldAddr)
		if !ok {
			add(use, Read)
			continue
		}

		for _, ref := range *field.Referrers() {
			switch ref := ref.(type) {
			case *ssa.DebugRef:
			case *ssa.UnOp, *ssa.FieldAddr, *ssa.IndexAddr:
				add(use, Read)
			case *ssa.Store:
				if ref.Addr == field {
					add(use, Write)
				} else {
					add(use, opAddress)
				}
			default:
				add(use, opAddress)
			}
		}
	}

	return users
}

// fieldUse is an instruction that selects a field.
type fieldUse struct {
	fn    *ssa.Function
	instr ssa.Instruction
	field string
}

// fieldUses returns the instructions that select a field of tn.
func (p *Program) fieldUses(tn *gotypes.TypeName) []fieldUse {
	var out []fieldUse

	for _, fn := range p.funcs {
		if isWrapper(fn) {
			continue
		}

		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				var (
					x ssa.Value
					i int
				)

				switch v := instr.(type) {
				case *ssa.FieldAddr:
					x, i = v.X, v.Field
				case *ssa.Field:
					x, i = v.X, v.Field
				default:
					continue
				}

				named := namedOf(x.Type())
				if named != nil && isType(named.Obj(), tn) {
					out = append(out, fieldUse{fn, instr, named.Underlying().(*gotypes.Struct).Field(i).Name()})
				}
			}
		}
	}

	return out
}

// Mutations holds the places that change an object of a struct type.
type Mutations struct {
	Type      string     `json:"type"`
	Mutations []Mutation `json:"mutations"`
}

// Mutation is a write to a field of an object, or to what the field leads to.
// Function is the one that gets to the object by its type; the write itself,
// at the position, may be in a function that is given the field, at the end of
// the chain.
type Mutation struct {
	Function string `json:"function"`
	Field    string `json:"field"`
	Effect
	// Fresh is set when the object was made by the function itself.
	Fresh bool `json:"fresh,omitempty"`
}

// ObjectMutations finds the writes to objects of a struct type.
func (p *Program) ObjectMutations(q FieldQuery) (*Mutations, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	tn, _, err := p.structType(q)
	if err != nil {
		return nil, err
	}

	out := &Mutations{Type: typeName(tn.Type()), Mutations: []Mutation{}}
	seen := make(map[string]bool)

	var last *ssa.Function

	for _, use := range p.fieldUses(tn) {
		if use.fn == last {
			continue
		}

		last = use.fn

		for _, e := range p.allEffects(use.fn) {
			field := ownField(e.loc.path, tn)
			if e.op != Write || field == "" || q.Field != "" && field != q.Field || e.next != nil && ownField(e.next.loc.path, tn) != "" {
				continue
			}

			m := Mutation{Function: p.idFor(use.fn), Field: field, Effect: p.render(use.fn, e), Fresh: madeBy(e.loc.origin, use.fn)}

			key := fmt.Sprint(m.Function, " ", m.Target, " ", m.Position, " ", m.Concurrent)
			if !seen[key] {
				seen[key] = true

				out.Mutations = append(out.Mutations, m)
			}
		}
	}

	slices.SortFunc(out.Mutations, func(a, b Mutation) int {
		return cmp.Or(cmp.Compare(a.Function, b.Function), comparePositions(a.Position, b.Position), cmp.Compare(a.Target, b.Target))
	})

	return out, nil
}

func madeBy(o *origin, fn *ssa.Function) bool { return o.kind == originAlloc && o.site.Parent() == fn }

// allEffects returns the reads and writes of fn, those of objects it makes
// included.
func (p *Program) allEffects(fn *ssa.Function) []*effect {
	r := p.flowOf(fn).record(nil)

	return slices.DeleteFunc(slices.Concat(r.sum.effects, r.local), func(e *effect) bool { return e.op.valued() })
}
