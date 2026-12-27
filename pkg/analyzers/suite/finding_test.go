package suite_test

import (
	"go/token"
	"testing"

	"golang.org/x/tools/go/analysis"
)

func TestFindingIgnoresTheOrderOfAFixsEdits(t *testing.T) {
	fset := token.NewFileSet()
	file := fset.AddFile("a.go", -1, 100)
	edit := func(at int, text string) analysis.TextEdit {
		return analysis.TextEdit{Pos: file.Pos(at), End: file.Pos(at + 1), NewText: []byte(text)}
	}
	render := func(edits ...analysis.TextEdit) string {
		d := analysis.Diagnostic{Pos: file.Pos(0), SuggestedFixes: []analysis.SuggestedFix{{TextEdits: edits}}}
		return finding(fset, &analysis.Analyzer{Name: "x"}, d)
	}

	first, second := edit(9, "a"), edit(20, "b")
	if got, want := render(second, first), render(first, second); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
