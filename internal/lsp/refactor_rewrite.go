package lsp

import (
	"go/ast"

	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

// invertIf offers to negate the condition of the innermost if statement at the
// selection, when it has an else block and no comment in its condition.
func invertIf(at *selected) *refactoring {
	s, _, ok := innermost[*ast.IfStmt](at.enclosing())
	if !ok {
		return nil
	}

	_, plain := s.Else.(*ast.BlockStmt)
	if !plain || refactor.CommentsIn(at.fset, at.file, at.offset(s.Cond.Pos()), at.offset(s.Cond.End())) {
		return nil
	}

	position := at.offset(s.Pos())

	return &refactoring{title: "Invert if condition", prepare: planned(
		func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
			return engine.InvertIf(ws, at.path, position)
		})}
}

// rewriter is the action that rewrites the selection as changes does, where it has changes to make.
func rewriter(title string, changes refactor.Rewriter) func(at *selected) *refactoring {
	return func(at *selected) *refactoring {
		if len(changes(at.fset, at.file, at.path, at.content, at.from, at.to)) == 0 {
			return nil
		}

		return &refactoring{title: title, prepare: planned(
			func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
				return engine.Rewrite(ws, at.path, at.from, at.to, changes)
			})}
	}
}
