package refactor

import (
	"go/ast"
	gotypes "go/types"
	"slices"

	"golang.org/x/tools/go/ast/inspector"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// fieldKeys are the elements of a file's composite literals that set a deleted
// field and can go with it.
type fieldKeys struct {
	*evaluator
	elts map[ast.Expr]bool
}

// splitFieldKeys takes the references out of blocking that set a field in a
// composite literal to a value without a call or receive.
func splitFieldKeys(v *analysis.View, blocking []types.Reference) (keys []*fieldKeys, rest []types.Reference) {
	byFile := make(map[string]*fieldKeys)
	rest = make([]types.Reference, 0, len(blocking))

	for _, ref := range blocking {
		f, seen := byFile[ref.File]
		if !seen {
			e, err := newEvaluator(v.Workspace, ref.File, v.Parser)
			if err == nil { // without type information the reference blocks
				f = &fieldKeys{evaluator: e, elts: make(map[ast.Expr]bool)}
				keys = append(keys, f)
			}

			byFile[ref.File] = f
		}

		if f == nil || !f.add(ref) {
			rest = append(rest, ref)
		}
	}

	return slices.DeleteFunc(keys, func(f *fieldKeys) bool { return len(f.elts) == 0 }), rest
}

// add records the element whose key ref is and reports whether it can go.
func (f *fieldKeys) add(ref types.Reference) bool {
	for c := range f.root.Preorder((*ast.KeyValueExpr)(nil)) {
		kv := c.Node().(*ast.KeyValueExpr)

		key, ok := kv.Key.(*ast.Ident)
		if !ok || key.Pos() != ref.Position {
			continue
		}

		field, ok := f.info.Uses[key].(*gotypes.Var)
		if !ok || !field.IsField() || f.effectsOf(kv.Value)[runs] {
			return false
		}

		f.elts[kv] = true

		return true
	}

	return false
}

// removals returns the changes that cut the elements out of their literals.
func (f *fieldKeys) removals() []types.Change {
	var changes []types.Change

	for c := range f.root.Preorder((*ast.CompositeLit)(nil)) {
		if f.insideRemoved(c) {
			continue
		}

		lit := c.Node().(*ast.CompositeLit)

		for i := 0; i < len(lit.Elts); i++ {
			if !f.elts[lit.Elts[i]] {
				continue
			}

			last := i
			for last+1 < len(lit.Elts) && f.elts[lit.Elts[last+1]] {
				last++
			}

			start, end := f.cutRange(lit, i, last)
			changes = append(changes, types.Change{
				File: f.file.Path, Start: start, End: end, OldText: string(f.file.OriginalContent[start:end]),
				Description: "Remove the key of a deleted field from a literal",
			})

			i = last
		}
	}

	return changes
}

func (f *fieldKeys) insideRemoved(c inspector.Cursor) bool {
	for kv := range c.Enclosing((*ast.KeyValueExpr)(nil)) {
		if f.elts[kv.Node().(*ast.KeyValueExpr)] {
			return true
		}
	}

	return false
}

// cutRange returns the source range of the elements first to last of lit with
// the comma that joins them to a neighbour, and their lines when they fill them.
func (f *fieldKeys) cutRange(lit *ast.CompositeLit, first, last int) (start, end int) {
	content := f.file.OriginalContent
	start, _ = nodeOffsets(f.ws, lit.Elts[first])
	_, end = nodeOffsets(f.ws, lit.Elts[last])
	closing := f.ws.FileSet.Position(lit.Rbrace).Offset

	comma := commaAfter(content[:closing], end)
	if comma == closing { // the last element, without a comma after it
		if first > 0 {
			_, start = nodeOffsets(f.ws, lit.Elts[first-1])
		}

		return start, end
	}

	end = comma + 1

	lineStart, lineEnd := wholeLines(content, start, pastTrailingLineComment(content, end))
	if lineStart != start {
		return lineStart, lineEnd
	}

	if last+1 < len(lit.Elts) && f.line(lit.Elts[last].End()) == f.line(lit.Elts[last+1].Pos()) {
		end, _ = nodeOffsets(f.ws, lit.Elts[last+1])
	}

	return start, end
}
