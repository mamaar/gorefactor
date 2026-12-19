package tests_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func mutationWorkspace(t *testing.T) string {
	t.Helper()

	return writeInlineWorkspace(t, map[string]string{
		"calc/calc.go": `package calc

func Less(a, b int) bool { return a < b }

func Max(a, b int) int {
	if a > b {
		return a
	}

	return b
}

func Unused(a int) int { return a - 1 }
`,
		"calc/calc_test.go": `package calc

import "testing"

func TestLess(t *testing.T) {
	if !Less(1, 2) || Less(2, 2) {
		t.Error("wrong")
	}
}

func TestMax(t *testing.T) {
	if Max(2, 1) != 2 || Max(1, 2) != 2 {
		t.Error("wrong")
	}
}
`,
	})
}

func firstMutant(t *testing.T, out map[string]any) map[string]any {
	t.Helper()

	mutants, _ := out["mutants"].([]any)
	if len(mutants) != 1 {
		t.Fatalf("got %d mutants, want 1: %v", len(mutants), out)
	}

	return mutants[0].(map[string]any)
}

// The path a small model takes: run, look at one survivor, ignore it, run again.
func TestMutation_RunReportIgnore(t *testing.T) {
	t.Parallel()

	dir := mutationWorkspace(t)

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	run := callJSON(t, sess, "mutation_run", map[string]any{"package": "calc", "wait_seconds": 1})
	for run["state"] == "running" {
		run = callJSON(t, sess, "mutation_run", map[string]any{"job": run["job"]})
	}

	if run["state"] != "done" {
		t.Fatalf("run = %v", run)
	}

	counts := run["packages"].([]any)[0].(map[string]any)["counts"].(map[string]any)
	if counts["survived"] != 1.0 || counts["uncovered"] == nil || counts["killed"] == nil || counts["pending"] != nil {
		t.Errorf("counts = %v, want one survivor beside killed and uncovered ones", counts)
	}

	report := callJSON(t, sess, "mutation_report", map[string]any{})

	m := firstMutant(t, report)
	if m["file"] != "calc/calc.go" || m["line"] != 6.0 || m["original"] != "a > b" || m["mutated"] != "a >= b" ||
		fmt.Sprint(m["tests"]) != "[calc:TestMax]" || report["total"] != 1.0 || report["remaining"] != 0.0 {
		t.Errorf("report = %v", report)
	}

	unknown := callTool(t, sess, "mutation_report", map[string]any{"package": "nosuch"})
	if !unknown.IsError || !strings.Contains(errText(unknown), `"nosuch"`) {
		t.Errorf("mutation_report of an unknown package = %s, want an error naming it", errText(unknown))
	}

	uncovered := callJSON(t, sess, "mutation_report", map[string]any{"status": "uncovered", "limit": 10})
	if !strings.Contains(fmt.Sprint(uncovered["mutants"]), "Unused") || strings.Contains(fmt.Sprint(uncovered["mutants"]), "Max") {
		t.Errorf("uncovered = %v, want only Unused", uncovered)
	}

	for _, args := range []map[string]any{{"id": m["id"], "reason": " "}, {"id": "calc/calc.go:Max:none:0", "reason": "x"}} {
		if !callTool(t, sess, "mutation_ignore", args).IsError {
			t.Errorf("mutation_ignore %v: no error", args)
		}
	}

	callJSON(t, sess, "mutation_ignore", map[string]any{"id": m["id"], "reason": "equal values give the same maximum"})

	content, err := os.ReadFile(filepath.Join(dir, ".gorefactor", "mutation-ignore.json"))
	if err != nil || !strings.Contains(string(content), "equal values") {
		t.Errorf("ignore file = %q, %v", content, err)
	}

	for range 2 {
		for status, want := range map[string]float64{"survived": 0, "ignored": 1} {
			got := callJSON(t, sess, "mutation_report", map[string]any{"status": status})["total"]
			if got != want {
				t.Errorf("%v %s mutants, want %v", got, status, want)
			}
		}

		callJSON(t, sess, "mutation_run", map[string]any{"function": "Max"})
	}
}

func TestMutation_BadInput(t *testing.T) {
	t.Parallel()

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), mutationWorkspace(t))
	defer sess.Close()

	for _, tt := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"mutation_report", nil, "start one with mutation_run"},
		{"mutation_run", map[string]any{}, "name a package"},
		{"mutation_run", map[string]any{"package": "nosuch"}, "no such package"},
		{"mutation_run", map[string]any{"package": "calc", "function": "Nosuch"}, "no mutants in scope"},
		{"mutation_run", map[string]any{"job": "mut-9"}, "no mutation job"},
		{"mutation_run", map[string]any{"changed_since": "HEAD"}, "git"},
	} {
		res := callTool(t, sess, tt.tool, tt.args)
		if !res.IsError || !strings.Contains(errText(res), tt.want) {
			t.Errorf("%s %v = %s, want an error with %q", tt.tool, tt.args, errText(res), tt.want)
		}
	}
}
