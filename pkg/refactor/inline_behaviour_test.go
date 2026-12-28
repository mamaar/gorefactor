package refactor

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mamaar/gorefactor/pkg/types"
)

// An inlining either is refused or leaves the program printing what it did.
func TestInlineKeepsWhatAConversionRead(t *testing.T) {
	variable := func(eng *DefaultEngine, ws *types.Workspace, main string) (*types.RefactoringPlan, error) {
		return eng.InlineVariable(ws, types.InlineVariableRequest{VariableName: "key", SourceFile: main})
	}
	call := func(eng *DefaultEngine, _ *types.Workspace, main string) (*types.RefactoringPlan, error) {
		return eng.InlineFunctionAcrossConfigs(types.InlineFunctionRequest{
			FunctionName: "f", SourceFile: main, TargetFiles: []string{main},
		})
	}

	cases := []struct {
		name, src string
		inline    func(*DefaultEngine, *types.Workspace, string) (*types.RefactoringPlan, error)
	}{
		{"a string of bytes", `func main() {
	b := []byte("a")
	key := string(b)
	b[0] = 'z'
	println(key)
}`, variable},
		{"a type parameter of a string", `func f[S ~string](b []byte) S {
	key := S(b)
	b[0] = 'z'
	return key
}

func main() { println(f[string]([]byte("abc"))) }`, variable},
		{"a type parameter of strings and bytes", `func f[S ~string | ~[]byte](b []byte) S {
	key := S(b)
	b[0] = 'z'
	return key
}

func main() { println(f[string]([]byte("abc"))) }`, variable},
		{"a type parameter converted to another", `func f[S ~[]byte | ~string, B ~[]byte | ~string](b B) S {
	key := S(b)
	if bytes, ok := any(b).([]byte); ok {
		bytes[0] = 'z'
	}
	return key
}

func main() { println(f[string]([]byte("abc"))) }`, variable},
		{"a type parameter of slices made from a string", `func f[S ~[]byte](s string) {
	key := S(s)
	key[0] = 'z'
	println(string(key))
}

func main() { f[[]byte]("abc") }`, variable},
		{"an array of a slice", `func main() {
	b := []int{1, 2}
	key := [2]int(b)
	b[0] = 9
	println(key[0])
}`, variable},
		{"a string of bytes as an argument", `func set(b []byte) string { b[0] = 'x'; return "" }

func f(s string, b []byte) string { return set(b) + s }

func main() {
	b := []byte("ab")
	println(f(string(b), b))
}`, call},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := "package main\n\n" + tc.src + "\n"
			eng, ws := writeExtractWorkspace(t, map[string]string{"main.go": src, "go.mod": "module example.com/x\n\ngo 1.25\n"})
			main := filepath.Join(ws.RootPath, "main.go")
			before := goRun(t, ws.RootPath)

			plan, err := tc.inline(eng, ws, main)
			if err != nil {
				t.Log("refused:", err)
				return
			}

			after, err := NewSerializer().ApplyChangesToContent([]byte(src), plan.Changes)
			if err != nil {
				t.Fatal(err)
			}

			err = os.WriteFile(main, after, 0o644)
			if err != nil {
				t.Fatal(err)
			}

			got := goRun(t, ws.RootPath)
			if got != before {
				t.Errorf("prints %q, printed %q\n%s", got, before, after)
			}
		})
	}
}
