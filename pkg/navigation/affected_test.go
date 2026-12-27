package navigation

import (
	"maps"
	"path/filepath"
	"slices"
	"testing"
)

// affectedBy returns the directories, relative to the root, that a change in
// dir affects.
func (p *project) affectedBy(t *testing.T, dir string) []string {
	t.Helper()

	s, err := p.nav.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Release()

	var out []string

	for d := range maps.Keys(s.Affected([]string{filepath.Join(p.root, dir)})) {
		rel, err := filepath.Rel(p.root, d)
		if err != nil {
			t.Fatal(err)
		}

		out = append(out, filepath.ToSlash(rel))
	}

	slices.Sort(out)

	return out
}

func TestSnapshot_AffectedFollowsTheImportsOfTestFilesOneStep(t *testing.T) {
	p := load(t, map[string]string{
		"go.mod":                 "module example.com/m\n\ngo 1.21\n",
		"a/a.go":                 "package a\n",
		"inner/x.go":             "package inner\n",
		"inner/x_test.go":        "package inner\n\nimport _ \"example.com/m/a\"\n",
		"inneruser/u.go":         "package inneruser\n\nimport _ \"example.com/m/inner\"\n",
		"outer/x.go":             "package outer\n",
		"outer/x_test.go":        "package outer_test\n\nimport _ \"example.com/m/a\"\n",
		"outeruser/u.go":         "package outeruser\n\nimport _ \"example.com/m/outer\"\n",
		"direct/d.go":            "package direct\n\nimport _ \"example.com/m/a\"\n",
		"testofdirect/t.go":      "package testofdirect\n",
		"testofdirect/t_test.go": "package testofdirect\n\nimport _ \"example.com/m/direct\"\n",
		// both reaches a from a test first and through direct in its own code.
		"both/b.go":      "package both\n\nimport _ \"example.com/m/direct\"\n",
		"both/b_test.go": "package both\n\nimport _ \"example.com/m/a\"\n",
		"bothuser/u.go":  "package bothuser\n\nimport _ \"example.com/m/both\"\n",
	})

	want := []string{"a", "both", "bothuser", "direct", "inner", "outer", "testofdirect"}
	if got := p.affectedBy(t, "a"); !slices.Equal(got, want) {
		t.Errorf("affected = %q, want %q", got, want)
	}
}
