package mutation

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mamaar/gorefactor/pkg/mutation/gorefactormut"
)

// buildOverlaid compiles the package in dir with files laid over the module.
func buildOverlaid(t *testing.T, dir string, files map[string][]byte) (binary string, err error) {
	t.Helper()

	tmp := t.TempDir()
	replace := make(map[string]string)

	for i, path := range slices.Sorted(maps.Keys(files)) {
		replace[path] = filepath.Join(tmp, fmt.Sprintf("%d.go", i))

		err := os.WriteFile(replace[path], files[path], 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}

	overlay, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(tmp, "overlay.json"), overlay, 0o644)
	if err != nil {
		t.Fatal(err)
	}

	binary = filepath.Join(tmp, "prog")
	cmd := exec.Command("go", "build", "-overlay", filepath.Join(tmp, "overlay.json"), "-o", binary, ".")
	cmd.Dir = dir

	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, out)
	}

	return binary, nil
}

// output runs a program and returns what it prints and whether it succeeds.
func output(binary string, mutant int) string {
	cmd := exec.Command(binary)

	cmd.Env = append(os.Environ(), fmt.Sprintf("%s=%d", gorefactormut.Env, mutant))

	out, err := cmd.Output()

	return fmt.Sprintf("%s%v", out, err)
}

func TestSwitch_EachMutantRunsLikeItsEditedSource(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("testdata", "src", "calc", "main.go"))
	if err != nil {
		t.Fatal(err)
	}

	ws, pkg := load(t, map[string]string{"main.go": string(src)})

	mutants, err := Generate(ws, pkg)
	if err != nil {
		t.Fatal(err)
	}

	sw, err := newSwitched(ws, pkg, mutants, 1)
	if err != nil {
		t.Fatal(err)
	}

	for _, i := range sw.unsupported {
		t.Errorf("no switch for %s", mutants[i].ID)
	}

	files, err := runtimeFiles(ws)
	if err != nil {
		t.Fatal(err)
	}

	maps.Copy(files, sw.files)

	switched, err := buildOverlaid(t, pkg.Dir, files)
	if err != nil {
		t.Fatal(err)
	}

	original, err := buildOverlaid(t, pkg.Dir, nil)
	if err != nil {
		t.Fatal(err)
	}

	want := output(original, 0)
	if got := output(switched, 0); got != want {
		t.Errorf("with no mutant on:\n%s\nwant\n%s", got, want)
	}

	var wg sync.WaitGroup

	limit := make(chan struct{}, 8)

	for i, m := range mutants {
		if m.LeavesUnused {
			continue
		}

		wg.Go(func() {
			limit <- struct{}{}

			defer func() { <-limit }()

			edited := string(src[:m.Start]) + m.Mutated + string(src[m.End:])

			binary, err := buildOverlaid(t, pkg.Dir, map[string][]byte{filepath.Join(pkg.Dir, "main.go"): []byte(edited)})
			if err != nil {
				t.Error(err)
				return
			}

			want, got := output(binary, 0), output(switched, i+1)
			if strings.Count(m.Original, "\n") == strings.Count(m.Mutated, "\n") && got != want {
				t.Errorf("%s (%q => %q):\n%s\nwant\n%s", m.ID, m.Original, m.Mutated, got, want)
			}
		})
	}

	wg.Wait()
}

// A comparison that converts to a named type cannot take a switch, nor can a
// shift that gets a named type from its context.
func TestSwitch_LeavesOutWhatDoesNotCompile(t *testing.T) {
	ws, pkg := load(t, map[string]string{
		"a.go": "package a\n\ntype B bool\n\ntype N int8\n\nfunc F(a, b int) (B, bool) {\n\tvar x B = a < b\n\treturn x, a > b\n}\n\nfunc G(n uint, m N) N {\n\treturn m & (1<<n - 1)\n}\n",
	})

	mutants, err := Generate(ws, pkg)
	if err != nil {
		t.Fatal(err)
	}

	sw, err := newSwitched(ws, pkg, mutants, 1)
	if err != nil {
		t.Fatal(err)
	}

	var left []string
	for _, i := range sw.unsupported {
		left = append(left, mutants[i].Original)
	}

	if !slices.Equal(left, []string{"a < b", "1<<n - 1"}) {
		t.Errorf("left out %q, want only a < b and 1<<n - 1", left)
	}
}
