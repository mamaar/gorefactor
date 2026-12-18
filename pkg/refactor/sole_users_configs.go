package refactor

import (
	"cmp"
	"fmt"
	"go/ast"
	gotypes "go/types"
	"maps"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// SoleUserFinding is an exported function that one other package uses.
type SoleUserFinding struct {
	Function string
	Package  string // import path
	User     string // import path of the package that uses it
	// OnlyTests is set when all uses are in test files.
	OnlyTests bool
	// NameTaken is set when User declares the name already.
	NameTaken bool
	File      string
	Line      int
	Column    int
}

// SoleUsersAcrossConfigs finds the hand-written functions that exactly one other
// package uses under any build configuration and their own package only tests.
// A function that belongs where it is, for having a type of its package in its
// signature or reading something unexported there, is left out.
func (e *DefaultEngine) SoleUsersAcrossConfigs() ([]SoleUserFinding, error) {
	run := &soleUsersRun{decls: make(map[types.SymbolKey]*functionUse)}

	views, err := e.beginRun(run)
	if err != nil {
		return nil, fmt.Errorf("sole users across configs: %w", err)
	}
	defer e.endRun(run)

	for _, v := range views {
		run.visit(v)
	}

	return run.report(views), nil
}

// functionUse is who uses one function.
type functionUse struct {
	SoleUserFinding
	users      map[string]bool // import paths
	production bool            // a use is outside test files
	tied       bool            // it cannot leave its package
}

type soleUsersRun struct {
	viewIndexes
	decls map[types.SymbolKey]*functionUse
}

func (r *soleUsersRun) visit(v *analysis.View) {
	idx := r.indexOf(v)

	for fn, decl := range buildFuncDeclIndex(v.Workspace) {
		if decl.Decl == nil || decl.Decl.Recv != nil || !fn.Exported() || decl.File.Generated || isTestFile(decl.File) {
			continue
		}

		key, ok := types.SymbolKeyOf(fn)
		if !ok {
			continue
		}

		u := r.decls[key]
		if u == nil {
			pos := v.Workspace.FileSet.Position(fn.Pos())
			u = &functionUse{users: make(map[string]bool)}
			u.Function, u.Package = fn.Name(), decl.Pkg.ImportPath
			u.File, u.Line, u.Column = decl.File.Path, pos.Line, pos.Column
			r.decls[key] = u
		}

		u.tied = u.tied || decl.Decl.Body == nil || tiedToPackage(decl, fn)
		u.addUses(idx, decl, fn)
	}

	r.planned(v, nil)
}

func isTestFile(f *types.File) bool { return strings.HasSuffix(f.Path, "_test.go") }

func (u *functionUse) addUses(idx *analysis.ReferenceIndex, decl *funcDecl, fn *gotypes.Func) {
	for _, use := range usesOf(idx, fn) {
		recursive := decl.Decl.Pos() <= use.Pos && use.Pos < decl.Decl.End()
		ownTest := use.Pkg.ImportPath == u.Package && isTestFile(use.File)

		if recursive || ownTest {
			continue
		}

		u.users[use.Pkg.ImportPath] = true
		u.production = u.production || !isTestFile(use.File)
	}
}

// tiedToPackage reports whether decl has something of its own package in its
// signature, or something unexported in its body.
func tiedToPackage(decl *funcDecl, fn *gotypes.Func) bool {
	tied := false

	ast.Inspect(decl.Decl, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || tied {
			return !tied
		}

		obj := decl.Pkg.TypesInfo.Uses[id]
		if obj == nil || obj == fn || obj.Pkg() != fn.Pkg() || !sharedInPackage(obj) {
			return true
		}

		tied = !obj.Exported() || id.Pos() < decl.Decl.Type.End()

		return !tied
	})

	return tied
}

// sharedInPackage reports whether obj is a declaration of its package or a field
// or method, as opposed to a local.
func sharedInPackage(obj gotypes.Object) bool {
	switch o := obj.(type) {
	case *gotypes.Var:
		if o.IsField() {
			return true
		}
	case *gotypes.Func:
		return true
	}

	return obj.Parent() == obj.Pkg().Scope()
}

func (r *soleUsersRun) report(views []*analysis.View) []SoleUserFinding {
	sole := make(map[types.SymbolKey]*functionUse)
	keys := make(types.SymbolKeySet)

	for key, u := range r.decls {
		if !u.tied && len(u.users) == 1 && !u.users[u.Package] {
			sole[key] = u
			keys[key] = struct{}{}
		}
	}

	for _, m := range uncheckedMentions(views, keys) {
		delete(sole, m.key)
	}

	out := make([]SoleUserFinding, 0, len(sole))

	for _, u := range sole {
		u.User = slices.Collect(maps.Keys(u.users))[0]
		u.OnlyTests, u.NameTaken = !u.production, declaredInAny(views, u.User, u.Function)
		out = append(out, u.SoleUserFinding)
	}

	slices.SortFunc(out, func(a, b SoleUserFinding) int {
		return cmp.Or(strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
	})

	return out
}
