package analysis

import (
	"go/ast"
	"go/token"
	gotypes "go/types"
	"maps"
	"slices"

	"github.com/mamaar/gorefactor/pkg/types"
)

// InterfaceAssertions returns, by the position of an interface method's name, a
// type assertion or type switch case outside the deleted nodes that names an
// interface with the method, in tests too. Dropping the method from the
// interface changes which values such a site matches.
func InterfaceAssertions(ws *types.Workspace, deleted map[ast.Node]bool) map[token.Pos]ImplicitUse {
	uses := make(map[token.Pos]ImplicitUse)

	eachTypedFile(ws, func(file *types.File, info *gotypes.Info) {
		assertionsIn(file, info, deleted, uses)
	})

	return uses
}

// eachTypedFile calls visit for every file of the type-checked packages of ws,
// tests included, with the type information of the package clause it belongs to.
func eachTypedFile(ws *types.Workspace, visit func(*types.File, *gotypes.Info)) {
	for _, key := range slices.Sorted(maps.Keys(ws.Packages)) {
		pkg := ws.Packages[key]
		if pkg.TypesInfo == nil {
			continue
		}

		for _, file := range slices.Concat(sortedFiles(pkg.Files), sortedFiles(pkg.TestFiles)) {
			info := pkg.TypesInfo
			if pkg.ExternalTestTypesInfo != nil && file.AST != nil && file.AST.Name.Name != pkg.Name {
				info = pkg.ExternalTestTypesInfo
			}

			visit(file, info)
		}
	}
}

func sortedFiles(files map[string]*types.File) []*types.File {
	return slices.Collect(func(yield func(*types.File) bool) {
		for _, name := range slices.Sorted(maps.Keys(files)) {
			if !yield(files[name]) {
				return
			}
		}
	})
}

func assertionsIn(file *types.File, info *gotypes.Info, deleted map[ast.Node]bool, uses map[token.Pos]ImplicitUse) {
	if file.AST == nil {
		return
	}

	record := func(typ ast.Expr, what string) {
		iface, ok := underlying(info.TypeOf(typ)).(*gotypes.Interface)
		if !ok {
			return
		}

		for m := range iface.Methods() {
			_, seen := uses[m.Origin().Pos()]
			if !seen {
				uses[m.Origin().Pos()] = ImplicitUse{Pos: typ.Pos(), File: file, Reason: what + " names an interface with the method, and would match more values without it"}
			}
		}
	}

	ast.Inspect(file.AST, func(n ast.Node) bool {
		if deleted[n] {
			return false
		}

		switch n := n.(type) {
		case *ast.TypeAssertExpr:
			if n.Type != nil {
				record(n.Type, "a type assertion")
			}
		case *ast.TypeSwitchStmt:
			for _, clause := range n.Body.List {
				for _, e := range clause.(*ast.CaseClause).List {
					record(e, "a type switch case")
				}
			}
		}

		return true
	})
}
