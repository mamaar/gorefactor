package refactor

import (
	"fmt"
	"go/ast"
	"go/token"
	gotypes "go/types"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// propagatedSymbols returns the methods that go with the method sym: the
// workspace interface methods it satisfies, the implementations of those, and
// so on, sym included. It refuses a symbol that is not a method and a method
// that satisfies an interface outside the workspace.
func propagatedSymbols(ws *types.Workspace, sym *types.Symbol) ([]*types.Symbol, error) {
	key, ok := symbolKeyOf(sym)
	if sym.Kind != types.MethodSymbol || !ok {
		return nil, &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: fmt.Sprintf("cannot propagate the deletion of %s: propagate applies to methods only", sym.Name),
		}
	}

	pkg := resolveSymbolPackage(ws, sym)
	if pkg == nil {
		return nil, fmt.Errorf("propagated symbols: package of %s not found", sym.Name)
	}

	seed, err := methodObject(pkg, findFileByPath(pkg, sym.File), key.Recv, sym.Name)
	if err != nil {
		return nil, err
	}

	members, err := methodClosure(surveyInterfaces(ws), seed, func(f *gotypes.Func, ext ifaceCandidate) error {
		return externalInterfaceError("delete", f, ext)
	})
	if err != nil {
		return nil, fmt.Errorf("propagated symbols: %w", err)
	}

	symbols := make([]*types.Symbol, len(members))

	for i, m := range members {
		err := stdMethodError("delete", m)
		if err != nil {
			return nil, err
		}

		symbols[i], err = memberSymbol(ws, m)
		if err != nil {
			return nil, err
		}
	}

	return symbols, nil
}

// deletedNodes returns the declarations targets cut.
func deletedNodes(targets []deletionTarget) map[ast.Node]bool {
	deleted := make(map[ast.Node]bool, len(targets))
	for _, t := range targets {
		deleted[t.node] = true
	}

	return deleted
}

// isInterfaceMethod reports whether t is a method declared in an interface.
func (t deletionTarget) isInterfaceMethod() bool {
	return t.symbol.Kind == types.MethodSymbol && t.field != nil
}

// assertionUses returns, for each interface method among targets, a blocker at
// the first type assertion or type switch case outside targets that names an
// interface with the method.
func assertionUses(ws *types.Workspace, targets []deletionTarget) []types.Blocker {
	var out []types.Blocker

	var asserts map[token.Pos]analysis.ImplicitUse

	for _, t := range targets {
		if !t.isInterfaceMethod() {
			continue
		}

		if asserts == nil {
			asserts = analysis.InterfaceAssertions(ws, deletedNodes(targets))
		}

		use, ok := asserts[t.symbol.Position]
		if ok {
			out = append(out, implicitUseBlocker(ws, t.symbol, use))
		}
	}

	return out
}
