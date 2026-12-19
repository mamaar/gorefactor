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

func TestInlineMethod_WithoutATargetFileInlinesEveryCall(t *testing.T) {
	files := map[string]string{
		"p/t.go":        "package p\n\ntype T struct{ N int }\n\nfunc (t T) Get(d int) int { return t.N + d }\n\nfunc Own(t T) int { return t.Get(1) }\n",
		"p/t_test.go":   "package p\n\nimport \"testing\"\n\nfunc TestIn(t *testing.T) { println(T{}.Get(2)) }\n",
		"p/ext_test.go": "package p_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/threadmcp/p\"\n)\n\nfunc TestExt(t *testing.T) {\n\tv := p.T{}\n\tprintln(v.Get(3))\n}\n",
		"q/q.go":        "package q\n\nimport \"example.com/threadmcp/p\"\n\ntype Getter interface{ Get(d int) int }\n\nvar _ Getter = p.T{}\n\nfunc Use(v p.T) int { return v.Get(4) }\n",
		"q/tagx.go":     "//go:build tagx\n\npackage q\n\nimport \"example.com/threadmcp/p\"\n\nfunc UseX(v p.T) int { return v.Get(5) }\n",
	}
	dir := writeInlineWorkspace(t, files)

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	callJSON(t, sess, "inline_method", map[string]any{"method_name": "Get", "source_struct": "T"})

	for file, want := range map[string]string{
		"p/t.go":        "func Own(t T) int { return t.N + 1 }",
		"p/t_test.go":   "println((T{}).N + 2)",
		"p/ext_test.go": "println(v.N + 3)",
		"q/q.go":        "return v.N + 4 }",
		"q/tagx.go":     "return v.N + 5 }",
	} {
		assertFileContains(t, dir, file, want)
	}

	assertFileContains(t, dir, "p/t.go", "func (t T) Get(d int) int { return t.N + d }")
	goVets(t, dir, "", "tagx")
}

func TestInlineMethod_WithoutATargetFileRefusesWhenTwoStructsAreCalled(t *testing.T) {
	app := func(pkg string) string {
		return "package " + pkg + "\n\ntype App struct{ N int }\n\nfunc (a App) Get() int { return a.N }\n"
	}
	use := func(pkg string) string { return "package " + pkg + "\n\nfunc Use(a App) int { return a.Get() }\n" }

	dir := writeInlineWorkspace(t, map[string]string{"a/app.go": app("a"), "b/app.go": app("b"), "a/use.go": use("a"), "b/use.go": use("b")})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	args := map[string]any{"method_name": "Get", "source_struct": "App"}

	res, text := sdCall(t, sess, "inline_method", args)
	if !res.IsError || !strings.Contains(text, "a/app.go and b/app.go") || !strings.Contains(text, "target_file") {
		t.Errorf("want a refusal naming both methods and target_file, got %v %s", res.IsError, text)
	}

	args["target_file"] = "b/use.go"
	callJSON(t, sess, "inline_method", args)
	assertFileContains(t, dir, "b/use.go", "return a.N }")
	assertFileUnchanged(t, dir, "a/use.go", use("a"))
}

func TestInlineMethod_WithoutATargetFileIgnoresASameNamedStructNobodyCalls(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"a/app.go": "package a\n\ntype App struct{}\n\nfunc (a App) Get() int { return 1 }\n",
		"b/app.go": "package b\n\ntype App struct{}\n\nfunc (a App) Get() int { return 2 }\n",
		"b/use.go": "//go:build tagx\n\npackage b\n\nfunc Use(a App) int { return a.Get() }\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	callJSON(t, sess, "inline_method", map[string]any{"method_name": "Get", "source_struct": "App"})
	assertFileContains(t, dir, "b/use.go", "return 2 }")
}
