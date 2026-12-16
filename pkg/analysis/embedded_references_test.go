package analysis

import (
	"fmt"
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
