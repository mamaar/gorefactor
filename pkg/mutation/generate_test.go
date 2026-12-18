package mutation

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// load type-checks the package made of files, at dir of a new module.
func load(t *testing.T, files map[string]string) (*types.Workspace, *types.Package) {
	t.Helper()

	root := t.TempDir()
	dir := filepath.Join(root, "a")

	err := os.Mkdir(dir, 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/m\n\ngo 1.22\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	for name, content := range files {
		err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}

	set, err := analysis.LoadWorkspaceSet(root, analysis.DefaultBuildConfig(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	v := set.Primary()
	pkg := v.Workspace.Packages[dir]
	v.Parser.EnsureTypeChecked(v.Workspace, pkg)

	return v.Workspace, pkg
}

func fixture(t *testing.T) map[string]string {
	t.Helper()

	files := make(map[string]string)

	for _, name := range []string{"a.go", "generated.go"} {
		content, err := os.ReadFile(filepath.Join("testdata", "src", "a", name))
		if err != nil {
			t.Fatal(err)
		}

		files[name] = string(content)
	}

	return files
}

func generate(t *testing.T, files map[string]string) []Mutant {
	t.Helper()

	ws, pkg := load(t, files)

	mutants, err := Generate(ws, pkg)
	if err != nil {
		t.Fatal(err)
	}

	return mutants
}

var (
	wantComment = regexp.MustCompile("// want .*")
	wantPattern = regexp.MustCompile("`([^`]*)`")
	comment     = regexp.MustCompile("//.*")
)

// oneLine returns code without comments and line breaks.
func oneLine(code string) string {
	return strings.Join(strings.Fields(comment.ReplaceAllString(code, "")), " ")
}

// TestGenerate compares the mutants that start on each line of the fixture
// with the patterns "operator: original => mutated" of its want comment.
// After the operator, "(unused)" marks one that leaves something unused.
func TestGenerate(t *testing.T) {
	files := fixture(t)
	got := make(map[string][]string)

	for _, m := range generate(t, files) {
		line := fmt.Sprintf("%s:%d", m.File, m.Line)

		op := string(m.Operator)
		if m.LeavesUnused {
			op += " (unused)"
		}

		got[line] = append(got[line], fmt.Sprintf("%s: %s => %s", op, oneLine(m.Original), oneLine(m.Mutated)))
	}

	for name, content := range files {
		for i, text := range strings.Split(content, "\n") {
			line := fmt.Sprintf("a/%s:%d", name, i+1)

			for _, want := range wantPattern.FindAllStringSubmatch(wantComment.FindString(text), -1) {
				pattern := regexp.MustCompile("^" + want[1] + "$")

				at := slices.IndexFunc(got[line], pattern.MatchString)
				if at < 0 {
					t.Errorf("%s: no mutant matches %q among %q", line, want[1], got[line])
					continue
				}

				got[line] = slices.Delete(got[line], at, at+1)
			}

			for _, extra := range got[line] {
				t.Errorf("%s: unexpected mutant %q", line, extra)
			}
		}
	}
}

func TestGenerate_EveryMutantTypeChecksOnItsOwn(t *testing.T) {
	files := fixture(t)

	for _, m := range generate(t, files) {
		name := filepath.Base(m.File)

		content := files[name]
		if content[m.Start:m.End] != m.Original {
			t.Fatalf("%s: the offsets hold %q, want %q", m.ID, content[m.Start:m.End], m.Original)
		}

		mutated := fixture(t)
		mutated[name] = content[:m.Start] + m.Mutated + content[m.End:]

		_, pkg := load(t, mutated)

		unused := pkg.TypesErr != nil && strings.Contains(pkg.TypesErr.Error(), "and not used")
		if unused != m.LeavesUnused || pkg.TypesErr != nil && !unused {
			t.Errorf("%s: leaves unused = %v, type error = %v", m.ID, m.LeavesUnused, pkg.TypesErr)
		}
	}
}

func ids(mutants []Mutant) []string {
	out := make([]string, len(mutants))
	for i, m := range mutants {
		out[i] = m.ID
	}

	return out
}

func TestGenerate_IDsAreUniqueAndSurviveEditsElsewhere(t *testing.T) {
	const f = "func (*A) F(a, b int) bool {\n\tif a < b {\n\t\treturn a < b\n\t}\n\n\treturn false\n}\n"

	before := ids(generate(t, map[string]string{"a.go": "package a\n\ntype T int\n\ntype A = T\n\n" + f}))
	if len(before) != len(slices.Compact(slices.Sorted(slices.Values(before)))) {
		t.Errorf("IDs repeat: %q", before)
	}

	repeated := slices.IndexFunc(before, func(id string) bool { return strings.HasPrefix(id, "a/a.go:T.F:flip-comparison:") })
	if repeated < 0 || !slices.Contains(before, before[repeated]+"#2") {
		t.Errorf("IDs = %q, want the second a < b told apart by a counter", before)
	}

	after := ids(generate(t, map[string]string{
		"a.go": "package a\n\ntype T int\n\ntype A = T\n\nfunc G(a, b int) bool { return a < b }\n\n" + strings.ReplaceAll(f, "a < b {", "a  <  b {"),
	}))
	for _, id := range before {
		if !slices.Contains(after, id) {
			t.Errorf("%s is gone after edits elsewhere: %q", id, after)
		}
	}
}

func TestGenerate_PackageWithTypeErrors(t *testing.T) {
	ws, pkg := load(t, map[string]string{"a.go": "package a\n\nfunc F() int { return missing }\n"})

	_, err := Generate(ws, pkg)
	if err == nil {
		t.Error("no error for a package that does not compile")
	}
}
