package tests_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestImplementInterface(t *testing.T) {
	const shapes = "package shapes\n\nimport (\n\t\"context\"\n\t\"fmt\"\n)\n\ntype Shape interface {\n\tfmt.Stringer\n\tDraw(ctx context.Context) error\n}\n\ntype Set[E comparable] interface {\n\tAdd(E)\n\tHas(E) bool\n}\n"

	cases := []struct {
		name string
		src  string // of p/t.go
		args map[string]any
		want []string // in the changed file, none for a refusal
		msg  string
	}{
		{
			"an interface of the standard library that nothing imports", "package p\n\ntype T struct{}\n",
			map[string]any{"type": "T", "interface": "context.Context"},
			[]string{"\"time\"", "func (t *T) Deadline() (deadline time.Time, ok bool) {", "func (t *T) Value(key any) any {"}, "",
		},
		{
			"embedded, of another package, by import path", "package p\n\n// T draws.\ntype T int\n\nfunc (x T) String() string { return \"\" }\n",
			map[string]any{"type": "T", "interface": "example.com/impl/shapes.Shape"},
			[]string{"func (x T) Draw(ctx context.Context) error {"}, "",
		},
		{
			"generic, with type arguments", "package p\n\ntype T struct{}\n",
			map[string]any{"type": "T", "interface": "shapes.Set[string]", "pointer_receiver": false},
			[]string{"func (t T) Add(string) {", "func (t T) Has(string) bool {"}, "",
		},
		{
			"generic, with the type's own parameters", "package p\n\ntype T[K comparable] struct{ k K }\n",
			map[string]any{"type": "T", "interface": "shapes.Set"},
			[]string{"func (t *T[K]) Add(K) {"}, "",
		},
		{
			"error", "package p\n\ntype T struct{}\n", map[string]any{"type": "T", "interface": "error"},
			[]string{"func (t *T) Error() string {"}, "",
		},
		{
			"a method of another signature", "package p\n\ntype T struct{}\n\nfunc (T) String() int { return 0 }\n",
			map[string]any{"type": "T", "interface": "fmt.Stringer"}, nil, "another signature",
		},
		{
			"a field of the name", "package p\n\ntype T struct{ Error string }\n",
			map[string]any{"type": "T", "interface": "error"}, nil, "has a field Error",
		},
		{
			"nothing lacks", "package p\n\ntype T struct{}\n\nfunc (T) Error() string { return \"\" }\n",
			map[string]any{"type": "T", "interface": "error"}, nil, "every method",
		},
		{
			"a constraint", "package p\n\nimport \"cmp\"\n\ntype T struct{}\n\nvar _ = cmp.Compare[int]\n",
			map[string]any{"type": "T", "interface": "cmp.Ordered"}, nil, "constrains type parameters",
		},
		{
			"an unexported method of another package", "package p\n\ntype T struct{}\n",
			map[string]any{"type": "T", "interface": "testing.TB"}, nil, "only testing can declare",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeInlineWorkspace(t, map[string]string{
				"go.mod":           "module example.com/impl\n\ngo 1.24\n",
				"shapes/shapes.go": shapes,
				"p/t.go":           tc.src,
			})

			sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
			defer sess.Close()

			res, err := sess.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: "implement_interface", Arguments: tc.args})
			if err != nil {
				t.Fatal(err)
			}

			after, err := os.ReadFile(filepath.Join(dir, "p/t.go"))
			if err != nil {
				t.Fatal(err)
			}

			if tc.want == nil {
				if !res.IsError || !strings.Contains(errText(res), tc.msg) || string(after) != tc.src {
					t.Errorf("got %s\n%s", errText(res), after)
				}

				return
			}

			if res.IsError {
				t.Fatal(errText(res))
			}

			for _, want := range tc.want {
				if !strings.Contains(string(after), want) {
					t.Errorf("no %q in\n%s", want, after)
				}
			}

			goVets(t, dir, "")
		})
	}
}

func TestImplementInterface_InATestFileAndDryRun(t *testing.T) {
	const src = "package p\n\ntype fake struct{}\n"

	dir := writeInlineWorkspace(t, map[string]string{
		"go.mod": "module example.com/impl\n\ngo 1.24\n", "p/p.go": "package p\n", "p/p_test.go": src,
	})
	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	t.Cleanup(func() { sess.Close() })

	args := map[string]any{"type": "fake", "interface": "io.Writer", "dry_run": true}

	out := callJSON(t, sess, "implement_interface", args)
	if out["diffs"] == nil {
		t.Errorf("no diffs in %v", out)
	}

	assertFileUnchanged(t, dir, "p/p_test.go", src)

	args["dry_run"] = false
	callJSON(t, sess, "implement_interface", args)
	assertFileContains(t, dir, "p/p_test.go", "func (f *fake) Write(p []byte) (n int, err error) {")
	goVets(t, dir, "")
}
