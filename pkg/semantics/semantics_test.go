package semantics

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// load returns the program of a module example.com/w made of files.
func load(t *testing.T, files map[string]string) *Program {
	t.Helper()
	return program(t, loadView(t, files), false)
}

func TestLoad_KeepsTheProgramUntilASourceChanges(t *testing.T) {
	v := loadView(t, map[string]string{"a/a.go": "package a\n\nfunc F() {}\n"})
	first := program(t, v, false)

	v.InvalidateReferenceIndex()

	if program(t, v, false) != first {
		t.Error("the program is built again though no source changed")
	}

	if program(t, v, true) == first {
		t.Error("the program with tests is the one without")
	}

	v.InvalidateDerived()

	if program(t, v, false) == first {
		t.Error("the program is kept though a source changed")
	}
}

func TestQuery_StopsWhenItsContextEndsAndTheNextOneGoesOn(t *testing.T) {
	p := load(t, map[string]string{"a/a.go": "package a\n\nvar G int\n\nfunc F() { g() }\n\nfunc g() { G++ }\n"})

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := p.Summary(ctx, "F", "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got error %v", err)
	}

	expect(t, effectsOf(t, p, "F"), "READ a.G via a.g", "WRITE a.G via a.g")
}

func TestQueries_AnswerTheSameOnEveryLoad(t *testing.T) {
	files := map[string]string{
		"a/a.go": `package a

type T struct{ N int; Next *T }

type Doer interface{ Do(*T) }

type A struct{ t *T }

func (a A) Do(t *T) { t.N = 1; a.t.Next = t }

type B struct{ t *T }

func (b B) Do(t *T) { b.t.N = t.N }

func Run(d Doer, t *T) { go d.Do(t); sink(t); t.N++ }

func sink(t *T) { t.Next.N++ }

func One(t *T) { Run(A{t}, t); sink(t) }

func Two(t *T) { Run(B{t}, t); each([]*T{t}, sink) }

func each[X any](xs []X, f func(X)) { for _, x := range xs { f(x) } }
`,
		"a/a_test.go": "package a\n\nfunc check(t *T) { One(t); each([]*T{t}, sink) }\n",
		"a/x_test.go": "package a_test\n\nimport \"example.com/w/a\"\n\nfunc check(t *a.T) { a.Two(t); a.One(t) }\n",
	}

	var first string

	for range 8 {
		p := program(t, loadView(t, maps.Clone(files)), true)
		ctx := t.Context()

		var answers []any

		add := func(answer any, err error) {
			if err != nil {
				t.Fatal(err)
			}

			answers = append(answers, answer)
		}

		add(p.CallStructure(ctx, StructureQuery{}))
		add(p.SharedState(ctx, SharedQuery{}))
		add(p.FieldUsage(ctx, FieldQuery{Type: "T"}))
		add(p.ObjectMutations(ctx, FieldQuery{Type: "T"}))

		for _, fn := range []string{"Run", "sink", "One", "Two", "each"} {
			add(p.Summary(ctx, fn, ""))
			add(p.CallGraph(ctx, CallGraphQuery{Symbol: fn, Direction: Callers, Depth: 3}))
			add(p.CallGraph(ctx, CallGraphQuery{Symbol: fn, Direction: Callees, Depth: 3}))
			add(p.ValueFlow(ctx, ValueFlowQuery{Symbol: fn, Value: "parameter[0]", Direction: Forward, Depth: 3, Limit: 8}))
			add(p.ValueFlow(ctx, ValueFlowQuery{Symbol: fn, Value: "parameter[0]", Direction: Backward, Depth: 3, Limit: 8}))
		}

		got, err := json.Marshal(answers)
		if err != nil {
			t.Fatal(err)
		}

		text := regexp.MustCompile(`"file":"[^"]*/`).ReplaceAllString(string(got), `"file":"`)
		if first == "" {
			first = text
		}

		if text != first {
			t.Fatalf("got\n%s\nthen\n%s", first, text)
		}
	}
}

func program(t *testing.T, v *analysis.View, includeTests bool) *Program {
	t.Helper()

	p, err := Load(t.Context(), v, includeTests)
	if err != nil {
		t.Fatal(err)
	}

	return p
}

func loadView(t *testing.T, files map[string]string) *analysis.View {
	t.Helper()
	root := t.TempDir()

	files["go.mod"] = "module example.com/w\n\ngo 1.24\n"
	for name, content := range files {
		path := filepath.Join(root, name)

		err := os.MkdirAll(filepath.Dir(path), 0o755)
		if err != nil {
			t.Fatal(err)
		}

		err = os.WriteFile(path, []byte(content), 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}

	set, err := analysis.LoadWorkspaceSet(root, analysis.DefaultBuildConfig(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	return set.Primary()
}
