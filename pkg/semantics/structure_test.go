package semantics

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestCallStructure_FanOutDepthGroupsAndReentry(t *testing.T) {
	p := load(t, map[string]string{
		"a/a.go": `package a

import "example.com/w/b"

func Top() { mid(); mid() }

func mid() { b.Do(hook) }

func hook() { even(3) }

func even(n int) { if n > 0 { odd(n - 1) } }

func odd(n int) { even(n - 1) }
`,
		"b/b.go": "package b\n\nfunc Do(f func()) { f(); leaf() }\n\nfunc leaf() {}\n",
	})

	got, err := p.CallStructure(t.Context(), StructureQuery{})
	if err != nil {
		t.Fatal(err)
	}

	var fns []string
	for _, f := range got.Functions {
		fns = append(fns, fmt.Sprintf("%s calls %d reaches %d depth %d callers %d", strings.TrimPrefix(f.ID, mod), f.Direct, f.Transitive, f.MaxDepth, f.Callers))
	}

	expect(t, fns,
		"a.Top calls 1 reaches 6 depth 5 callers 0",
		"a.mid calls 1 reaches 5 depth 4 callers 1",
		"b.Do calls 2 reaches 4 depth 3 callers 1",
		"a.hook calls 1 reaches 2 depth 2 callers 1",
		"a.even calls 1 reaches 2 depth 1 callers 2",
		"a.odd calls 1 reaches 2 depth 1 callers 1",
		"b.leaf calls 0 reaches 0 depth 0 callers 1",
	)

	if got.Functions[0].ID != mod+"a.Top" {
		t.Errorf("the function reaching most is not first: %s", got.Functions[0].ID)
	}

	if len(got.Recursive) != 1 || !slices.Equal(got.Recursive[0], []string{mod + "a.even", mod + "a.odd"}) {
		t.Errorf("recursive groups %v", got.Recursive)
	}

	var pkgs []string
	for _, c := range got.PackageCalls {
		pkgs = append(pkgs, fmt.Sprintf("%s->%s %d+%d", strings.TrimPrefix(c.From, mod), strings.TrimPrefix(c.To, mod), c.Exact, c.Potential))
	}

	expect(t, pkgs, "a->b 1+0", "b->a 0+1")

	if len(got.Reentries) != 1 {
		t.Fatalf("re-entries %+v", got.Reentries)
	}

	re := got.Reentries[0]

	var chain []string
	for _, c := range re.Chain {
		chain = append(chain, strings.TrimPrefix(c.Callee, mod))
	}

	if re.Package != mod+"a" || re.From != mod+"a.mid" || !slices.Equal(chain, []string{"b.Do", "a.hook"}) || re.Certainty != Possible {
		t.Errorf("re-entry %+v", re)
	}
}

func TestCallStructure_ScopeAndLimit(t *testing.T) {
	p := load(t, map[string]string{
		"a/a.go": "package a\n\nimport \"example.com/w/b\"\n\nfunc A() { b.B() }\n\nfunc C() {}\n",
		"b/b.go": "package b\n\nfunc B() {}\n",
	})

	got, err := p.CallStructure(t.Context(), StructureQuery{Scope: []string{mod + "a"}, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}

	if len(got.Functions) != 1 || got.Functions[0].ID != mod+"a.A" || got.Functions[0].Transitive != 1 || !got.Truncated {
		t.Errorf("got %+v", got)
	}
}
