package analysis

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
)

func TestFindReferencesIndexed_CountsEmbeddingAsAReference(t *testing.T) {
	set, root := loadSet(t, map[string]string{
		"a/a.go": `package a

type Base struct{ N int }

type Local struct{ Base }

type Pointer struct{ *Base }

type Generic[T any] struct{ V T }

type Instance struct{ Generic[int] }
`,
		"b/b.go": `package b

import "example.com/w/a"

type Remote struct {
	a.Base
}
`,
	})
	v := set.Primary()
	pkg := checkedPackage(t, v, filepath.Join(root, "a"))
	checkedPackage(t, v, filepath.Join(root, "b"))

	idx, err := v.ReferenceIndex()
	if err != nil {
		t.Fatal(err)
	}

	for name, want := range map[string][]string{
		"Base":    {"a.go:5", "a.go:7", "b.go:6"},
		"Generic": {"a.go:11"},
	} {
		refs, err := v.Resolver.FindReferencesIndexed(pkg.Symbols.Types[name], idx)
		if err != nil {
			t.Fatal(err)
		}

		var got []string
		for _, r := range refs {
			got = append(got, fmt.Sprintf("%s:%d", filepath.Base(r.File), r.Line))
		}

		slices.Sort(got)

		if !slices.Equal(got, want) {
			t.Errorf("references to %s = %v, want %v", name, got, want)
		}
	}
}

// Without type information a call is matched through the methods of the
// receiver's interface, its embedded interfaces included.
func TestFindReferencesIndexed_CallThroughEmbeddingInterfaceWithoutTypes(t *testing.T) {
	set, root := loadSet(t, map[string]string{
		"a/a.go": `package a

type Saver interface{ Save() }

type Middle interface{ Saver }

type Store interface {
	Middle
	Load()
}

func Use(s Store) { s.Save() }
`,
	})
	v := set.Primary()
	ws := v.Workspace
	pkg := ws.Packages[filepath.Join(root, "a")]

	resolver := NewSymbolResolver(ws, slog.New(slog.DiscardHandler))

	symbol, err := resolver.ResolveSymbol(pkg, "Saver.Save")
	if err != nil {
		t.Fatal(err)
	}

	refs, err := resolver.FindReferencesIndexed(symbol, resolver.BuildReferenceIndex())
	if err != nil {
		t.Fatal(err)
	}

	if len(refs) != 1 || refs[0].Line != 12 {
		t.Errorf("got %d references, want the call through Store on line 12", len(refs))
	}
}
