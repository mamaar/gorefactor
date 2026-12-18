package tests_test

import (
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func embeddedSourceFiles() map[string]string {
	return map[string]string{
		"main.go":    "package main\n\nimport \"example.com/threadmcp/gen\"\n\nfunc main() { _ = gen.Source }\n",
		"gen/gen.go": "package gen\n\nimport \"embed\"\n\n// Source is copied into other modules.\n//\n//go:embed rt/rt.go\nvar Source embed.FS\n",
		"gen/rt/rt.go": "package rt\n\nfunc Add(a, b int) int { return sum(a, b) }\n\nfunc sum(a, b int) int { return a + b }\n\n" +
			"func dead() {}\n\ntype T struct{}\n\nfunc (T) M() {}\n",
		"gen/rt/other.go": "package rt\n\ntype unrelated int\n\nfunc Other() {}\n",
		"gen/gen_test.go": "package gen\n\nimport _ \"embed\"\n\n//go:embed sample/s.go\nvar sample string\n",
		"gen/sample/s.go": "package sample\n\nfunc Sample() {}\n",
	}
}

func TestUnused_EmbeddedSourceIsUsed(t *testing.T) {
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, embeddedSourceFiles()))
	defer sess.Close()

	_, unused := sdCall(t, sess, "unused", map[string]any{"include_exported": true})
	_, lint := sdCall(t, sess, "lint", map[string]any{"analyzers": []string{"unusedexport"}})

	for _, name := range []string{"Add", "sum", "T", "M"} {
		if strings.Contains(unused, `"name": "`+name+`"`) {
			t.Errorf("unused lists %s of an embedded file:\n%s", name, unused)
		}
	}

	for _, name := range []string{"dead", "Other", "Sample"} {
		if !strings.Contains(unused, `"name": "`+name+`"`) {
			t.Errorf("unused misses %s:\n%s", name, unused)
		}
	}

	if strings.Contains(lint, "rt.go") || !strings.Contains(lint, "other.go") {
		t.Errorf("unusedexport: want findings in other.go and none in rt.go:\n%s", lint)
	}
}

func TestSafeDelete_EmbeddedSource(t *testing.T) {
	dir := writeInlineWorkspace(t, embeddedSourceFiles())

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	for symbol, file := range map[string]string{"Add": "gen/rt/rt.go", "T.M": "gen/rt/rt.go", "Sample": "gen/sample/s.go"} {
		res, text := sdCall(t, sess, "safe_delete", map[string]any{"symbol": symbol, "source_file": file})
		if !res.IsError || !strings.Contains(text, "go:embed") {
			t.Errorf("%s: want a refusal naming go:embed, got %s", symbol, text)
		}
	}

	forced := callJSON(t, sess, "safe_delete", map[string]any{"symbol": "Add", "source_file": "gen/rt/rt.go", "force": true, "dry_run": true})
	if forced["skipped_sites"] == nil {
		t.Errorf("forced delete reports no skipped site: %v", forced)
	}

	for symbol, file := range map[string]string{"dead": "gen/rt/rt.go", "Other": "gen/rt/other.go"} {
		callJSON(t, sess, "safe_delete", map[string]any{"symbol": symbol, "source_file": file})

		if strings.Contains(readRel(t, dir, file), "func "+symbol) {
			t.Errorf("%s was not deleted", symbol)
		}
	}
}
