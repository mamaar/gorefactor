package refactor

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/pkg/types"
)

func TestRemoveParamLosesNoComment(t *testing.T) {
	cases := map[string]string{
		"between arguments": "func f(a, b int) { println(a) }\n\nfunc main() {\n\tf(1, // keep\n\t\t2)\n}\n",
		"among parameters":  "func f(a int, // keep\n\tb int) {\n\tprintln(a)\n}\n\nfunc main() { f(1, 2) }\n",
	}

	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			eng, ws := writeExtractWorkspace(t, map[string]string{"main.go": "package main\n\n" + src})
			main := filepath.Join(ws.RootPath, "main.go")

			plan, err := eng.ChangeSignatureAcrossConfigs(ChangeSignatureRequest{
				FunctionName: "f", SourceFile: main, NewParams: []Parameter{{"a", "int"}},
				Scope: types.WorkspaceScope, Subcommand: "remove_param", NewParamPosition: -1,
			})
			if err != nil {
				t.Log("refused:", err)
				return
			}

			after, err := NewSerializer().ApplyChangesToContent([]byte("package main\n\n"+src), plan.Changes)
			if err != nil {
				t.Fatal(err)
			}

			if !strings.Contains(string(after), "// keep") {
				t.Errorf("the comment is lost:\n%s", after)
			}
		})
	}
}
