package tests_test

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

const fixableBody = `
func wrap() error {
	if err := work(); err != nil {
		return err
	}

	return nil
}

func work() error { return nil }

func negated(a, b bool) bool { return !(!a && !b) }

func joined() string { return "a" + "b" }

func branches(s string) int {
	isA := s == "a"
	isB := s == "b"

	if isA {
		return 1
	} else if isB {
		return 2
	}

	return 3
}

func chain(n int) {
	if n == 1 {
		println(1)
	} else if n == 2 {
		println(2)
	} else if n == 3 {
		println(3)
	}
}

func guard(n int) {
	if n > 0 {
		println(1)
		println(2)
		println(3)
	}
}

func deep(a, b, c bool) int {
	if a {
		if b {
			if c {
				return 1
			} else {
				return 2
			}
		} else {
			return 3
		}
	} else {
		println(1)
		println(2)
		println(3)
		return 4
	}
}
`

func TestFixers_SkipGeneratedFilesAndFixTheRest(t *testing.T) {
	t.Parallel()

	for _, tool := range []string{
		"fix_if_init_assignments", "fix_error_wrapping", "fix_boolean_branching", "fix_deep_if_else_chains",
		"fix_switchable_if_chains", "fix_early_returns", "fix_redundant_negations",
		"fix_adjacent_string_literals",
	} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()

			files := map[string]string{
				"go.mod":     genModule,
				"g/g_gen.go": genHeader + "package g\n" + fixableBody,
				"h/h.go":     "package h\n" + fixableBody,
			}
			dir := writeInlineWorkspace(t, files)

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			preview := callJSON(t, sess, tool, map[string]any{"dry_run": true})
			if preview["blocking_issue"] != nil {
				t.Errorf("blocking_issue = %v", preview["blocking_issue"])
			}

			out := callJSON(t, sess, tool, map[string]any{})

			want := []any{filepath.Join("g", "g_gen.go")}
			if !reflect.DeepEqual(out["generated_files"], want) {
				t.Errorf("generated_files = %v, want %v", out["generated_files"], want)
			}

			if readFile(t, filepath.Join(dir, "g/g_gen.go")) != files["g/g_gen.go"] {
				t.Error("the generated file was edited")
			}

			if readFile(t, filepath.Join(dir, "h/h.go")) == files["h/h.go"] {
				t.Error("the hand-written file was not fixed")
			}

			goVet(t, dir)
		})
	}
}

func TestLint_CountsGeneratedFilesInsteadOfReportingThem(t *testing.T) {
	t.Parallel()

	dir := writeInlineWorkspace(t, map[string]string{
		"go.mod":     genModule,
		"g/g_gen.go": genHeader + "package g\n" + fixableBody,
		"h/h.go":     "package h\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "lint", map[string]any{})
	if out["total_count"] != 0.0 || out["generated_files_skipped"] != 1.0 {
		t.Errorf("total_count = %v, generated_files_skipped = %v, want 0 and 1", out["total_count"], out["generated_files_skipped"])
	}
}

func TestFixIfInit_SitesAroundANolintOneStillCompile(t *testing.T) {
	t.Parallel()

	dir := writeInlineWorkspace(t, map[string]string{
		"go.mod": genModule,
		"h/h.go": `package h

func f() error { return nil }

func G() {
	if err := f(); err != nil {
		return
	}

	if err := f(); err != nil { //nolint:ifinit // kept
		return
	}

	if err := f(); err != nil {
		return
	}
}
`,
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	callJSON(t, sess, "fix_if_init_assignments", map[string]any{})

	if got := readFile(t, filepath.Join(dir, "h/h.go")); strings.Count(got, "if err := f()") != 1 {
		t.Errorf("want only the nolint site left:\n%s", got)
	}

	goVet(t, dir)
}
