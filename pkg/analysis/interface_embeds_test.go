package analysis

import (
	"io"
	"log/slog"
	"slices"
	"testing"
)

// Without type information a method call is matched by the declared type of its receiver.
func TestFindReferencesIndexed_UntypedEmbeddedInterfaces(t *testing.T) {
	root := writeWorkspace(t, map[string]string{
		"base/b.go": "package base\n\ntype Reader interface{ Read() }\n",
		"app/a.go": `package app

import "example.com/w/base"

type Cross interface{ base.Reader }
type Twice interface{ Cross }
type Loop interface{ Loop; base.Reader }

func a(r base.Reader) { r.Read() }
func b(r Cross)       { r.Read() }
func c(r Twice)       { r.Read() }
func d(r Loop)        { r.Read() }
func e(r error)       { r.Read() }
`,
	})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	set, err := LoadWorkspaceSet(root, DefaultBuildConfig(), logger)
	if err != nil {
		t.Fatal(err)
	}

	ws := set.Primary().Workspace
	for _, pkg := range ws.Packages {
		pkg.TypesInfo, pkg.TypesPkg = nil, nil
	}

	read, err := ws.Packages[ws.ImportToPath["example.com/w/base"]].Symbols.FindSymbol("Reader.Read")
	if err != nil {
		t.Fatal(err)
	}

	resolver := NewSymbolResolver(ws, logger)

	refs, err := resolver.FindReferencesIndexed(read, resolver.BuildReferenceIndex())
	if err != nil {
		t.Fatal(err)
	}

	var lines []int
	for _, ref := range refs {
		lines = append(lines, ref.Line)
	}

	slices.Sort(lines)

	if !slices.Equal(lines, []int{9, 10, 11, 12}) {
		t.Errorf("references on lines %v, want 9 to 12", lines)
	}
}
