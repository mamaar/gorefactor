package tests_test

import (
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

// An external test that passes p's types through q, which imports p, must be
// checked against one build of p, as go test builds it.
func TestChangeSignature_ExternalTestPassingTypesThroughImporterOfItsPackageIsNotRefused(t *testing.T) {
	const (
		q    = "package q\n\nimport \"example.com/xt/p\"\n\nfunc Run(c *p.Cfg) int { return 1 }\n"
		ext  = "package p_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/xt/p\"\n\t\"example.com/xt/q\"\n)\n\nfunc TestExt(t *testing.T) { _ = q.Run(p.NewCfg()) }\n"
		base = "package p\n\ntype Cfg struct{}\n\nfunc NewCfg() *Cfg { return &Cfg{} }\n"
	)

	for name, files := range map[string]map[string]string{
		"package with an in-package test": {"p/in_test.go": "package p\n\nimport \"testing\"\n\nfunc TestIn(t *testing.T) { _ = NewCfg() }\n"},
		"package without one":             {},
	} {
		t.Run(name, func(t *testing.T) {
			files["go.mod"] = "module example.com/xt\n\ngo 1.22\n"
			files["p/p.go"], files["q/q.go"], files["p/ext_test.go"] = base, q, ext

			dir := writeInlineWorkspace(t, files)
			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)

			defer sess.Close()

			res := changeSig(t, sess, map[string]any{
				"function_name": "Run", "source_file": "q/q.go", "subcommand": "add_param", "params": []map[string]any{{"name": "c", "type": "*p.Cfg"}, {"name": "m", "type": "int"}}, "position": 1, "default_value": "0",
			})
			if res.IsError {
				t.Fatalf("refused: %s", errText(res))
			}

			assertFileContains(t, dir, "p/ext_test.go", "q.Run(p.NewCfg(), 0)")
			goVets(t, dir, "")
		})
	}
}
