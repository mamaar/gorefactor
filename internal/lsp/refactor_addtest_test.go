package lsp

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testsPass runs the tests of the module made of files, as go test vets them.
func testsPass(t *testing.T, files map[string]string, args ...string) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "go", append(append([]string{"test"}, args...), "./...")...)
	cmd.Dir = writeFiles(t, files)
	cmd.Env = append(os.Environ(), "GOFLAGS=")

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Errorf("go test: %v\n%s\n%s", err, out, strings.Join(slices.Collect(maps.Values(files)), "\n"))
	}
}

func TestServe_TheAddedTestPasses(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		args      []string
		want      []string
	}{
		{"a function that returns a function", "func |F() (func(), int) { return nil, 0 }\n", nil, []string{"wantNil bool"}},
		{"a file with a build line", "func |G() {}\n", []string{"-tags=special"}, []string{"//go:build !special\n"}},
		{"a function called t", "func |t(n int) int { return n }\n", nil, nil},
		{"a function called tt", "func |tt(n int) int { return n }\n", nil, nil},
		{"a function called tests", "func |tests() {}\n", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := "package a\n\n"
			if len(tc.args) > 0 {
				head = "//go:build !special\n\n" + head
			}

			text, within := markedSelection(t, head+tc.src)
			files := map[string]string{"go.mod": "module example.com/a\n\ngo 1.24\n", "a.go": text, "doc.go": "package a\n"}

			root := writeFiles(t, files)
			c := generateClient(t, root)

			actions := refactorActionsAt(t, c, filepath.Join(root, "a.go"), within)

			i := slices.IndexFunc(actions, func(a codeAction) bool { return a.Kind == "source.addTest" })
			if i < 0 {
				t.Fatalf("offered %v", titles(actions))
			}

			changed := editedFiles(t, result[codeAction](t, c.ask(t, "codeAction/resolve", actions[i])), root, files)

			for _, want := range tc.want {
				if !strings.Contains(changed["a_test.go"], want) {
					t.Errorf("no %q in\n%s", want, changed["a_test.go"])
				}
			}

			testsPass(t, changed, tc.args...)
		})
	}
}
