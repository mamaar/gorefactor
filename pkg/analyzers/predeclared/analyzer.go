// Package predeclared finds declarations that shadow predeclared identifiers.
package predeclared

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

// Analyzer reports variables, constants, types, functions, parameters and
// imports named like a predeclared identifier. Fields, methods and labels
// shadow nothing.
var Analyzer = &analysis.Analyzer{
	Name: "predeclared",
	Doc:  "detects declarations that shadow predeclared identifiers",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if ok && id != file.Name && types.Universe.Lookup(id.Name) != nil && shadows(pass.TypesInfo, id) {
				pass.Reportf(id.Pos(), "%s shadows a predeclared identifier", id.Name)
			}

			return true
		})
	}

	return nil, nil //nolint:nilnil // an analyzer without a result
}

// shadows reports whether id declares a name that hides the predeclared one.
func shadows(info *types.Info, id *ast.Ident) bool {
	obj, declares := info.Defs[id]
	if !declares {
		return false
	}

	switch obj := obj.(type) {
	case *types.Var:
		return !obj.IsField()
	case *types.Func:
		return obj.Signature().Recv() == nil
	case *types.Label:
		return false
	}

	return true // nil stands for the variable of a type switch
}
