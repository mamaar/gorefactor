package tests_test

import (
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

// A tool that writes a file with CRLF line ends keeps them on every line.
func TestTools_KeepCarriageReturns(t *testing.T) {
	const src = "package main\r\n\r\nimport \"fmt\"\r\n\r\ntype T struct{}\r\n\r\nfunc name() string { return \"x\" }\r\n\r\nfunc main() {\r\n\tfmt.Println(name())\r\n}\r\n"

	for _, tc := range []struct {
		tool, source string
		args         map[string]any
	}{
		{"rename_symbol", src, map[string]any{"symbol": "name", "new_name": "title"}},
		{"extract_function", src, map[string]any{"source_file": "main.go", "start_line": 10, "end_line": 10, "new_function_name": "show"}},
		{"implement_interface", src, map[string]any{"type": "T", "interface": "fmt.Stringer"}},
		{"touch", strings.Replace(src, "func main() {", "func   main() {", 1), map[string]any{"files": []string{"main.go"}}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			dir := writeInlineWorkspace(t, map[string]string{"main.go": tc.source})

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			res, err := sess.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: tc.tool, Arguments: tc.args})
			if err != nil {
				t.Fatal(err)
			}

			if res.IsError {
				t.Fatal(errText(res))
			}

			after := readFile(t, dir+"/main.go")
			if after == tc.source || strings.Count(after, "\n") != strings.Count(after, "\r\n") {
				t.Errorf("wrote %q", after)
			}
		})
	}
}
