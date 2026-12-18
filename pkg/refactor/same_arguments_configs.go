package refactor

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// SameArgumentFinding is a parameter every call passes the same constant for.
type SameArgumentFinding struct {
	Function  string
	Param     string
	Index     int
	Value     string // as the first call spells it
	CallSites int
	File      string
	Line      int
	Column    int
}

// SameArgumentsAcrossConfigs finds the parameters of hand-written functions that
// their body reads but at least two calls, and no other use under any build
// configuration, all pass the same constant or nil for. A function that is used
// as a value, or a method that satisfies an interface, has callers it cannot see
// and is left out. Calls from outside the workspace are not visible either.
func (e *DefaultEngine) SameArgumentsAcrossConfigs() ([]SameArgumentFinding, error) {
	run := &sameArgumentsRun{
		decls:  make(map[paramKey]*sameArgument),
		hidden: make(map[declKey]bool),
		shapes: make(map[declKey]string),
	}

	views, err := e.beginRun(run)
	if err != nil {
		return nil, fmt.Errorf("same arguments across configs: %w", err)
	}
	defer e.endRun(run)

	for _, v := range views {
		run.visit(v)
	}

	return run.report(views), nil
}

// sameArgument is what the calls seen so far pass for one parameter.
type sameArgument struct {
	SameArgumentFinding
	constant string // the value of every call, as argumentConstant returns it
	first    token.Pos
	calls    map[token.Pos]bool // by Lparen
	differs  bool
}

type sameArgumentsRun struct {
	viewIndexes
	decls map[paramKey]*sameArgument
	// hidden holds the functions that have callers the run cannot judge.
	hidden map[declKey]bool
	shapes map[declKey]string
}

func (r *sameArgumentsRun) visit(v *analysis.View) {
	idx := r.indexOf(v)
	decls := buildFuncDeclIndex(v.Workspace)
	survey := surveyInterfaces(v.Workspace)

	for fn, decl := range decls {
		if decl.Decl == nil || decl.Decl.Body == nil || decl.File.Generated || fn.Signature().Params().Len() == 0 {
			continue
		}

		symbol, ok := types.SymbolKeyOf(fn)
		if !ok {
			continue
		}

		key := declKey{symbol, fn.Pkg().Name()}

		shape := declShape(decl)
		if r.shapes[key] != "" && r.shapes[key] != shape {
			r.hidden[key] = true
		}

		r.shapes[key] = shape

		if isTestEntryPoint(decl.File.Path, decl.Decl) || satisfiesInterface(survey, fn) || len(idx.NonCallUsesOf(fn)) > 0 {
			r.hidden[key] = true
			continue
		}

		for _, site := range idx.CallSitesOf(fn) {
			r.addCall(v, key, fn, decl, site)
		}
	}

	r.planned(v, nil)
}

// satisfiesInterface reports whether fn is a method that calls may reach through
// an interface.
func satisfiesInterface(survey *ifaceSurvey, fn *gotypes.Func) bool {
	if fn.Signature().Recv() == nil {
		return false
	}

	if stdMethodOf(fn.Name(), fn) != nil {
		return true
	}

	members, err := methodClosure(survey, fn, func(*gotypes.Func, ifaceCandidate) error {
		return fmt.Errorf("outside the workspace")
	})

	return err != nil || len(members) > 1
}

func (r *sameArgumentsRun) addCall(v *analysis.View, key declKey, fn *gotypes.Func, decl *funcDecl, site analysis.CallSite) {
	params := fn.Signature().Params()

	fixed := params.Len()
	if fn.Signature().Variadic() {
		fixed--
	}

	info := site.Pkg.TypesInfo

	called, ok := info.TypeOf(site.Call.Fun).(*gotypes.Signature)
	if !ok || called.Params().Len() != params.Len() || len(site.Call.Args) < fixed {
		r.hidden[key] = true // a method expression or f(g())
		return
	}

	for i := range fixed {
		name := paramIdent(decl.Decl, i)
		if name == nil || name.Name == "_" {
			continue
		}

		uses, ok := paramUses(decl.Pkg.TypesInfo, decl.Decl, name)
		if !ok || len(uses) == 0 {
			continue
		}

		arg := ast.Unparen(site.Call.Args[i])

		id, ok := arg.(*ast.Ident)
		if ok && slices.Contains(uses, id) && keepsValue(r.indexOf(v), decl.Decl, name, decl.Pkg.TypesInfo.Defs[name]) {
			continue // a recursive call that hands the parameter on
		}

		pk := paramKey{key, i}

		a := r.decls[pk]
		if a == nil {
			pos := v.Workspace.FileSet.Position(fn.Pos())
			a = &sameArgument{calls: make(map[token.Pos]bool), constant: argumentConstant(info, arg)}
			a.Function, a.Param, a.Index = key.displayName(), name.Name, i
			a.File, a.Line, a.Column = decl.File.Path, pos.Line, pos.Column
			r.decls[pk] = a
		}

		a.add(site.Call.Lparen, arg, argumentConstant(info, arg))
	}
}

func (a *sameArgument) add(call token.Pos, arg ast.Expr, constant string) {
	a.calls[call] = true
	a.differs = a.differs || constant == "" || constant != a.constant

	if a.first == token.NoPos || call < a.first {
		a.first, a.Value = call, gotypes.ExprString(arg)
	}
}

// argumentConstant identifies the constant, with its type, or nil arg passes, or
// returns "".
func argumentConstant(info *gotypes.Info, arg ast.Expr) string {
	tv := info.Types[arg]

	switch {
	case tv.IsNil():
		return "nil"
	case tv.Value != nil:
		return tv.Value.Kind().String() + " " + tv.Value.ExactString() + " " + gotypes.TypeString(tv.Type, nil)
	}

	return ""
}

func (r *sameArgumentsRun) report(views []*analysis.View) []SameArgumentFinding {
	same := make(map[paramKey]*sameArgument)
	keys := make(types.SymbolKeySet)

	for pk, a := range r.decls {
		if !a.differs && len(a.calls) > 1 && !r.hidden[pk.declKey] {
			same[pk] = a
			keys[pk.SymbolKey] = struct{}{}
		}
	}

	mentioned := make(types.SymbolKeySet)
	for _, m := range uncheckedMentions(views, keys) {
		mentioned[m.key] = struct{}{}
	}

	var out []SameArgumentFinding

	for pk, a := range same {
		if !mentioned.Has(pk.SymbolKey) {
			a.CallSites = len(a.calls)
			out = append(out, a.SameArgumentFinding)
		}
	}

	slices.SortFunc(out, func(a, b SameArgumentFinding) int {
		return cmp.Or(strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column), cmp.Compare(a.Index, b.Index))
	})

	return out
}
