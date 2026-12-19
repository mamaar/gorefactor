package tests_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

const negatedBranching = `
func negated(s string) int {
	notA := s != "a"
	isB := s == "b"
	if isB {
		return 1
	} else if notA {
		return 2
	}
	return 3
}
`

const safeBranching = `
func safe(s string) int {
	isA := s == "a"
	isB := s == "b"
	if isA {
		return 1
	} else if isB {
		return 2
	}
	return 3
}
`

func unfixableFunctions(t *testing.T, out map[string]any) []string {
	t.Helper()

	var names []string

	items, _ := out["unfixable"].([]any)
	for _, item := range items {
		m := item.(map[string]any)
		names = append(names, m["function_name"].(string))

		if m["reason"] == "" {
			t.Errorf("no reason given: %v", m)
		}
	}

	return names
}

func TestFixBooleanBranching_ReportsWhatItLeavesAlone(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		src       string
		rewritten bool
	}{
		"beside a fixable one": {"package p\n" + negatedBranching + safeBranching, true},
		"on its own":           {"package p\n" + negatedBranching, false},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := writeInlineWorkspace(t, map[string]string{"p/p.go": tt.src})

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			out := callJSON(t, sess, "fix_boolean_branching", map[string]any{})

			got := unfixableFunctions(t, out)
			if len(got) != 1 || got[0] != "negated" {
				t.Errorf("unfixable = %v, want negated", got)
			}

			after := readFile(t, filepath.Join(dir, "p/p.go"))
			if !strings.Contains(after, strings.TrimSpace(negatedBranching)) {
				t.Errorf("the unsafe function was edited:\n%s", after)
			}

			if strings.Contains(after, "switch s {") != tt.rewritten {
				t.Errorf("rewritten = %v, want %v:\n%s", !tt.rewritten, tt.rewritten, after)
			}

			goVet(t, dir)
		})
	}
}
