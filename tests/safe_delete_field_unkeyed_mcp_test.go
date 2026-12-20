package tests_test

import (
	"os/exec"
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

func TestSafeDelete_FieldUsedUnnamedInADependentPackageOrExternalTestIsRefused(t *testing.T) {
	const decl = "package p\n\ntype T struct {\n\tA int\n\tF string\n}\n\ntype U struct {\n\tA int\n\tF string\n}\n"

	for _, tc := range []struct{ name, file, src string }{
		{"positional literal in another package", "q/q.go", "package q\n\nimport \"example.com/threadmcp/p\"\n\nvar _ = p.T{1, \"a\"}\n"},
		{"struct conversion in another package", "q/q.go", "package q\n\nimport \"example.com/threadmcp/p\"\n\nfunc Use(t p.T) p.U { return p.U(t) }\n"},
		{"positional literal in an external test", "p/p_test.go", "package p_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/threadmcp/p\"\n)\n\nfunc TestX(t *testing.T) { _ = p.T{1, \"a\"} }\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			files := map[string]string{
				"p/p.go": decl,
				tc.file:  tc.src,
				// a keyed literal makes the field deletable by itself
				"r/r.go": "package r\n\nimport \"example.com/threadmcp/p\"\n\nvar _ = p.T{A: 1, F: \"a\"}\n",
			}
			dir := writeInlineWorkspace(t, files)

			vet := exec.Command("go", "vet", "-composites=false", "./...")
			vet.Dir = dir

			if out, err := vet.CombinedOutput(); err != nil {
				t.Fatalf("go vet failed: %v\n%s", err, out)
			}

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			res, text := sdCall(t, sess, "safe_delete", map[string]any{"symbol": "T.F", "source_file": "p/p.go"})
			if !res.IsError || !strings.Contains(text, "type errors") || !strings.Contains(text, tc.file) {
				t.Errorf("want a refusal with type errors naming %s, got %v %s", tc.file, res.IsError, text)
			}

			assertFileUnchanged(t, dir, "p/p.go", decl)
			assertFileUnchanged(t, dir, tc.file, tc.src)
		})
	}
}

func TestSafeDelete_FieldOfAnErrorWrappedByFmtIsDeletedButOneConvertedToAnyIsNot(t *testing.T) {
	const errType = "package p\n\nimport \"fmt\"\n\ntype E struct {\n\tOp   string\n\tcode int\n}\n\nfunc (e *E) Error() string { return e.Op }\n\n"

	for _, tc := range []struct {
		name, use string
		deleted   bool
	}{
		{"wrapped as error", "func Wrap() error {\n\tvar err error = &E{Op: \"x\"}\n\treturn fmt.Errorf(\"do: %w\", err)\n}\n", true},
		{"converted to any", "func Show(e *E) { fmt.Println(any(e)) }\n", false},
		{"held in a struct converted to any", "type W struct{ Err error }\n\nfunc Show(e *E) { fmt.Println(any(W{Err: e})) }\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			src := errType + tc.use
			dir := writeInlineWorkspace(t, map[string]string{"p/p.go": src})
			goVets(t, dir, "")

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			res, text := sdCall(t, sess, "safe_delete", map[string]any{"symbol": "E.code", "source_file": "p/p.go"})
			if res.IsError == tc.deleted {
				t.Fatalf("want deleted=%v, got error=%v %s", tc.deleted, res.IsError, text)
			}

			if !tc.deleted {
				assertFileUnchanged(t, dir, "p/p.go", src)
				return
			}

			assertFileOmits(t, dir, "p/p.go", "code int")
			goVets(t, dir, "")
		})
	}
}
