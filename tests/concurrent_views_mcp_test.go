package tests_test

import (
	"sync"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

// Fails under the race detector when a tool uses the views of the build
// configurations while another run releases them.
func TestToolsSharingTheBuildConfigurationsRunTogether(t *testing.T) {
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, map[string]string{
		"go.mod":        "module example.com/c\n\ngo 1.24\n",
		"p/p.go":        "package p\n\ntype I interface{ M() }\n\ntype T struct{}\n\nfunc (T) M() {}\n\nfunc F() { G() }\n",
		"p/p_linux.go":  "package p\n\nfunc G() {}\n",
		"p/p_other.go":  "//go:build !linux\n\npackage p\n\nfunc G() {}\n",
		"p/p_plan9.go":  "package p\n\nvar _ I = T{}\n",
		"cmd/c/main.go": "package main\n\nimport \"example.com/c/p\"\n\nfunc main() { p.F() }\n",
	}))
	defer sess.Close()

	calls := map[string]map[string]any{
		"diagnostics":          {},
		"find_implementations": {"type": "I"},
		"add_context_parameter": {
			"function_name": "G", "source_file": "p/p_linux.go", "thread": true, "entry_package": "cmd/c", "dry_run": true,
		},
	}

	// Each round is a new chance for the runs to overlap.
	for range 20 {
		var wg sync.WaitGroup

		for tool, args := range calls {
			wg.Go(func() {
				res, err := sess.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: tool, Arguments: args})
				switch {
				case err != nil:
					t.Errorf("%s: %v", tool, err)
				case res.IsError:
					t.Errorf("%s: %s", tool, errText(res))
				}
			})
		}

		wg.Wait()
	}
}
