package tests_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestComplexity_SortsAcrossPackages(t *testing.T) {
	ifs := func(n int) string { return strings.Repeat("\tif x > 0 {\n\t\tx--\n\t}\n", n) }

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, map[string]string{
		"a/a.go": "package a\n\nfunc Low(x int) {\n" + ifs(1) + "}\n\nfunc TieA(x int) {\n" + ifs(2) + "}\n",
		"b/b.go": "package b\n\nfunc High(x int) {\n" + ifs(5) + "}\n\nfunc TieB(x int) {\n" + ifs(2) + "}\n",
		"c/c.go": "package c\n\nfunc Mid(x int) {\n" + ifs(3) + "}\n",
	}))
	defer sess.Close()

	var out struct {
		Results []struct {
			Function string `json:"function"`
		} `json:"results"`
	}

	err := json.Unmarshal([]byte(errText(callTool(t, sess, "complexity", map[string]any{"min_complexity": 2}))), &out)
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, r := range out.Results {
		got = append(got, r.Function)
	}

	if want := []string{"High", "Mid", "TieA", "TieB", "Low"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
