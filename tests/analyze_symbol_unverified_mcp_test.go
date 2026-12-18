package tests_test

import (
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestAnalyzeSymbol_ListsUsesAnImportCycleHides(t *testing.T) {
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, map[string]string{
		"base/b.go":  "package base\n\nimport \"example.com/threadmcp/app\"\n\nvar _ app.L\n\ntype Reader interface{ Read() }\n\nfunc Free() { Free() }\n",
		"app/a.go":   "package app\n\nimport \"example.com/threadmcp/base\"\n\ntype L int\n\nfunc f(r base.Reader) { base.Free(); r.Read() }\n",
		"other/o.go": "package other\n\nfunc Free() {}\n\nfunc g() { Free(); var x int = \"s\"; _ = x }\n",
	}))
	defer sess.Close()

	for symbol, refs := range map[string]float64{"Free": 1, "Reader.Read": 0} {
		got := callJSON(t, sess, "analyze_symbol", map[string]any{"symbol": symbol, "package": "base"})

		unverified, _ := got["unverified_references"].([]any)
		if got["reference_count"] != refs || len(unverified) != 1 {
			t.Errorf("%s: want %v references and 1 unverified, got %v", symbol, refs, got)
			continue
		}

		site, _ := unverified[0].(map[string]any)
		file, _ := site["file"].(string)
		reason, _ := site["reason"].(string)

		if !strings.HasSuffix(file, "app/a.go") || site["line"] != 7.0 || !strings.Contains(reason, "import cycle") {
			t.Errorf("%s: unverified = %v", symbol, site)
		}
	}

	got := callJSON(t, sess, "analyze_symbol", map[string]any{"symbol": "Free", "package": "other"})
	if got["reference_count"] != 1.0 || got["unverified_references"] != nil {
		t.Errorf("a resolved use next to a type error: %v", got)
	}
}
