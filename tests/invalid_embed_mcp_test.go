package tests_test

import (
	"slices"
	"testing"
)

const invalidEmbedSource = `package p

type Store interface{ Save() }

type Problem interface{ Error() string }

type ByValue struct{ Undefined }

type ByPointer struct{ *Undefined }

type Deeper struct{ ByValue }

// Own declares what Store asks for, whatever Undefined has.
type Own struct{ Undefined }

func (*Own) Save() {}
`

func TestFindImplementations_ATypeEmbeddingAnUndefinedOneHasOnlyTheMethodsFound(t *testing.T) {
	files := func() map[string]string { return map[string]string{"p/p.go": invalidEmbedSource} }

	out, errMsg := findImplementations(t, files(), map[string]any{"type": "Store"})
	if errMsg != "" {
		t.Fatal(errMsg)
	}

	if got := entryNames(t, out, "implementations"); !slices.Equal(got, []string{"*Own"}) {
		t.Errorf("implementations of Store = %q, want *Own only", got)
	}

	for _, name := range []string{"ByValue", "ByPointer", "Deeper"} {
		out, errMsg = findImplementations(t, files(), map[string]any{"type": name})
		if errMsg != "" {
			t.Fatal(errMsg)
		}

		if got := entryNames(t, out, "interfaces"); len(got) != 0 {
			t.Errorf("interfaces of %s = %q", name, got)
		}
	}

	out, errMsg = findImplementations(t, files(), map[string]any{"type": "Own"})
	if errMsg != "" {
		t.Fatal(errMsg)
	}

	if got := entryNames(t, out, "interfaces"); !slices.Equal(got, []string{"*Store"}) {
		t.Errorf("interfaces of Own = %q, want *Store only", got)
	}
}
