package refactor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/pkg/types"
)

func TestMoveParamTakesTheArgumentsAlong(t *testing.T) {
	const src = `package main

import "fmt"

func join(a string, b, c int, rest ...string) { fmt.Println(a, b, c, rest) }

func next() int { return 7 }

func main() {
	x, y := 1, 2
	join("a", x, y)
	join("a", x, y, "r", "s")
	join("a", 3, next())
}
`

	cases := []struct {
		name   string
		params []Parameter
		want   string // of the result, or of the refusal
	}{
		{"swapped", []Parameter{{"b", "int"}, {"a", "string"}, {"c", "int"}, {"rest", "...string"}}, `join(x, "a", y, "r", "s")`},
		{"a constant may pass a call", []Parameter{{"a", "string"}, {"c", "int"}, {"b", "int"}, {"rest", "...string"}}, ""},
		{"variadic first", []Parameter{{"rest", "...string"}, {"a", "string"}, {"b", "int"}, {"c", "int"}}, "must stay last"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng, ws := writeExtractWorkspace(t, map[string]string{"main.go": src})
			main := filepath.Join(ws.RootPath, "main.go")

			plan, err := eng.ChangeSignatureAcrossConfigs(ChangeSignatureRequest{
				FunctionName: "join", SourceFile: main, NewParams: tc.params,
				Scope: types.WorkspaceScope, Subcommand: "move_param", NewParamPosition: -1,
			})

			if tc.name == "variadic first" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v", err)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if tc.name != "swapped" {
				return
			}

			after, err := NewSerializer().ApplyChangesToContent([]byte(src), plan.Changes)
			if err != nil {
				t.Fatal(err)
			}

			if !strings.Contains(string(after), tc.want) || !strings.Contains(string(after), "func join(b int, a string, c int, rest ...string)") {
				t.Errorf("got:\n%s", after)
			}

			before := goRun(t, ws.RootPath)

			err = os.WriteFile(main, after, 0o644)
			if err != nil {
				t.Fatal(err)
			}

			if got := goRun(t, ws.RootPath); got != before {
				t.Errorf("prints %q, printed %q", got, before)
			}
		})
	}
}

func TestMoveParamRefusesWhatItCannotFollow(t *testing.T) {
	cases := map[string]string{
		"func value":   "func f(a, b int) {}\n\nfunc main() {\n\tg := f\n\tg(1, 2)\n}\n",
		"call order":   "func f(a, b int) {}\n\nfunc n() int { return 1 }\n\nfunc main() {\n\tx := 1\n\tf(x, n())\n}\n",
		"a comment":    "func f(a, b int) {}\n\nfunc main() {\n\tf(1, /* two */ 2)\n}\n",
		"an interface": "type i interface{ f(a, b int) }\n\ntype s struct{}\n\nfunc (s) f(a, b int) {}\n\nfunc main() { var _ i = s{} }\n",
	}

	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			eng, ws := writeExtractWorkspace(t, map[string]string{"main.go": "package main\n\n" + src})

			fn := "f"
			if name == "an interface" {
				fn = "s.f"
			}

			_, err := eng.ChangeSignatureAcrossConfigs(ChangeSignatureRequest{
				FunctionName: fn, SourceFile: filepath.Join(ws.RootPath, "main.go"), NewParams: []Parameter{{"b", "int"}, {"a", "int"}},
				Scope: types.WorkspaceScope, Subcommand: "move_param", NewParamPosition: -1,
			})
			if err == nil {
				t.Fatal("not refused")
			}

			t.Log(err)
		})
	}
}
