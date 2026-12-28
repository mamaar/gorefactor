package tests_test

import (
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

// What a file left out of the build declares is not declared a second time.
func TestRefactoringTools_HeedFilesTheBuildLeavesOut(t *testing.T) {
	const (
		src     = "package main\n\ntype T struct{}\n\nfunc (T) Get() int { return 1 }\n\nfunc main() {\n\tn := 1\n\tn++\n\tprintln(n, T{}.Get())\n}\n"
		windows = "package main\n\nfunc (T) String() string { return \"\" }\n\nfunc (T) method() {}\n\nfunc function() {}\n\ntype Getter interface{}\n"
	)

	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"implement_interface", map[string]any{"type": "T", "interface": "fmt.Stringer"}},
		{"extract_function", map[string]any{"source_file": "main.go", "start_line": 9, "end_line": 9, "new_function_name": "function"}},
		{"extract_interface", map[string]any{"source_struct": "T", "interface_name": "Getter", "methods": []string{"Get"}}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			dir := writeInlineWorkspace(t, map[string]string{"main.go": src, "o_windows.go": windows})

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			res, err := sess.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: tc.tool, Arguments: tc.args})
			if err != nil {
				t.Fatal(err)
			}

			if !res.IsError || !strings.Contains(errText(res), "o_windows.go") {
				t.Errorf("got %s\n%s", errText(res), readFile(t, dir+"/main.go"))
			}

			assertFileUnchanged(t, dir, "main.go", src)
		})
	}
}
