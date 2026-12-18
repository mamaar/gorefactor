package tests_test

import (
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestInlineMethod_PicksTheStructWhoseMethodTheTargetCalls(t *testing.T) {
	const test = "package registry_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/threadmcp/lease\"\n\t\"example.com/threadmcp/registry\"\n)\n\n" +
		"func TestIt(t *testing.T) {\n\tl, r := lease.App{N: 1}, registry.App{N: 1}\n\tprintln(l.Own(), CALLS)\n}\n"

	inline := map[string]any{"method_name": "Get", "source_struct": "App", "target_file": "registry/registry_test.go"}

	for _, tc := range []struct {
		name, leaseGet, calls string
		want                  string // in the target file afterwards, or
		wantErr               string
	}{
		{"other App types lack the method", "", "r.Get()", "println(l.Own(), r.N*2)", ""},
		{"another App has it too", "func (a App) Get() int { return a.N * 3 }\n", "r.Get()", "println(l.Own(), r.N*2)", ""},
		{"both are called", "func (a App) Get() int { return a.N * 3 }\n", "r.Get(), l.Get()", "", "lease/lease.go and registry/registry.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeInlineWorkspace(t, map[string]string{
				"lease/lease.go":            "package lease\n\ntype App struct{ N int }\n\nfunc (a App) Own() int { return a.N }\n\n" + tc.leaseGet,
				"party/party.go":            "package party\n\ntype App struct{}\n",
				"audit/audit.go":            "package audit\n\ntype App struct{}\n",
				"registry/registry.go":      "package registry\n\ntype Other struct{}\n\nfunc (Other) Get() int { return 0 }\n\ntype App struct{ N int }\n\nfunc (a App) Get() int { return a.N * 2 }\n",
				"registry/registry_test.go": strings.Replace(test, "CALLS", tc.calls, 1),
			})
			goVets(t, dir, "")

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			res, text := sdCall(t, sess, "inline_method", inline)
			if tc.wantErr != "" {
				if !res.IsError || !strings.Contains(text, tc.wantErr) {
					t.Errorf("want an error with %q, got %v %s", tc.wantErr, res.IsError, text)
				}

				return
			}

			if res.IsError {
				t.Fatal(text)
			}

			assertFileContains(t, dir, "registry/registry_test.go", tc.want)
			goVets(t, dir, "")
		})
	}
}

func TestInlineMethod_RefusesABodyTheTargetPackageCannotHold(t *testing.T) {
	const test = "package registry_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/threadmcp/registry\"\n)\n\n" +
		"func TestIt(t *testing.T) { println(registry.App{}.Get()) }\n"

	dir := writeInlineWorkspace(t, map[string]string{
		"registry/registry.go":      "package registry\n\ntype App struct{ n int }\n\nfunc (a App) Get() int { return a.n }\n",
		"registry/registry_test.go": test,
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	args := map[string]any{"method_name": "Get", "source_struct": "App", "target_file": "registry/registry_test.go", "dry_run": true}

	preview := callJSON(t, sess, "inline_method", args)
	if issue, _ := preview["blocking_issue"].(string); !strings.Contains(issue, "type errors") {
		t.Errorf("blocking_issue = %q", issue)
	}

	args["dry_run"] = false

	res, text := sdCall(t, sess, "inline_method", args)
	if !res.IsError || !strings.Contains(text, "type errors") {
		t.Errorf("want a refusal, got %v %s", res.IsError, text)
	}

	assertFileUnchanged(t, dir, "registry/registry_test.go", test)
}
