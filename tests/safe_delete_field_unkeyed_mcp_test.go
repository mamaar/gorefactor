package tests_test

import (
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestSafeDelete_FieldWithoutKeyedLiteralsIsCheckedAndRefusedWhereItIsUsedUnnamed(t *testing.T) {
	const decl = "package p\n\nimport (\n\t\"encoding/json\"\n\t\"io\"\n)\n\nvar _, _ = json.Marshal, io.EOF\n\ntype T struct {\n\tA int\n\tF string\n}\n\ntype U struct {\n\tA int\n\tF string\n}\n\n"

	for _, tc := range []struct{ name, use, want string }{
		{"positional literal", "var _ = T{1, \"a\"}", "type errors"},
		{"struct conversion", "func Use(t T) U { return U(t) }", "type errors"},
		{"encoded by value", "func Use(t T) { _, _ = json.Marshal(t) }", "reflection"},
		{"decoded into a pointer", "func Use(r io.Reader) {\n\tvar t T\n\t_ = json.NewDecoder(r).Decode(&t)\n}", "reflection"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			src := decl + tc.use + "\n"
			dir := writeInlineWorkspace(t, map[string]string{"p/p.go": src})
			goVets(t, dir, "")

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			args := map[string]any{"symbol": "T.F", "source_file": "p/p.go"}

			res, text := sdCall(t, sess, "safe_delete", args)
			if !res.IsError || !strings.Contains(text, tc.want) || !strings.Contains(text, "p.go:") {
				t.Errorf("want a refusal with %q naming the site, got %v %s", tc.want, res.IsError, text)
			}

			assertFileUnchanged(t, dir, "p/p.go", src)

			args["force"] = true
			out := callJSON(t, sess, "safe_delete", args)

			if skipped, _ := out["skipped_sites"].([]any); len(skipped) == 0 {
				t.Errorf("want the site in skipped_sites, got %v", out["skipped_sites"])
			}

			assertFileOmits(t, dir, "p/p.go", "\tF string\n}\n\ntype U")
		})
	}
}
