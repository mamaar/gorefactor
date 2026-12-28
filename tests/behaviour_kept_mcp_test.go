package tests_test

import (
	"os/exec"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

// A refactoring tool either refuses or leaves the program printing what it did.
func TestRefactoringTools_KeepWhatTheProgramPrints(t *testing.T) {
	extract := func(src string) map[string]any {
		lineOf := func(mark string) int {
			before, _, _ := strings.Cut(src, mark)
			return strings.Count(before, "\n") + 1
		}

		return map[string]any{
			"source_file": "main.go", "start_line": lineOf("// from") + 1, "end_line": lineOf("// to") - 1,
			"new_function_name": "extracted",
		}
	}

	for _, tc := range []struct {
		name, tool, src string
	}{
		{
			"a function literal writes around itself", "extract_function",
			"package main\n\nfunc main() {\n\tn := 0\n\tadd := func() {\n\t\t// from\n\t\tn = n + 1\n\t\t// to\n\t}\n\tadd()\n\tprintln(n)\n}\n",
		},
		{
			"a flag set before the block", "extract_function",
			"package main\n\nimport (\n\t\"flag\"\n\t\"os\"\n)\n\nfunc main() {\n\tos.Args = []string{\"x\", \"-name\", \"x\"}\n\tvar name string\n" +
				"\tflag.StringVar(&name, \"name\", \"\", \"\")\n\t// from\n\tflag.Parse()\n\tprintln(name)\n\t// to\n}\n",
		},
		{
			"a string of bytes", "inline_variable",
			"package main\n\nfunc main() {\n\tb := []byte(\"a\")\n\tkey := string(b)\n\tb[0] = 'z'\n\tprintln(key)\n}\n",
		},
		{
			"a conversion to a type parameter", "inline_variable",
			"package main\n\nfunc f[S ~string](b []byte) S {\n\tkey := S(b)\n\tb[0] = 'z'\n\treturn key\n}\n\nfunc main() {\n\tprintln(f[string]([]byte(\"abc\")))\n}\n",
		},
		{
			"a raw string", "extract_function",
			"package main\n\nfunc main() {\n\tif true {\n\t\t// from\n\t\ts := `a\n\t\tb`\n\t\tprintln(s)\n\t\t// to\n\t}\n}\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeInlineWorkspace(t, map[string]string{"main.go": tc.src})

			printed := func() string {
				cmd := exec.CommandContext(t.Context(), "go", "run", ".")
				cmd.Dir = dir

				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("go run: %v\n%s\n%s", err, out, readFile(t, dir+"/main.go"))
				}

				return string(out)
			}
			before := printed()

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			args := map[string]any{"source_file": "main.go", "variable_name": "key"}
			if tc.tool == "extract_function" {
				args = extract(tc.src)
			}

			res, err := sess.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: tc.tool, Arguments: args})
			if err != nil {
				t.Fatal(err)
			}

			if res.IsError {
				t.Log("refused:", errText(res))
				return
			}

			if after := printed(); after != before {
				t.Errorf("prints %q, printed %q\n%s", after, before, readFile(t, dir+"/main.go"))
			}
		})
	}
}
