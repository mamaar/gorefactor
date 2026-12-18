package tests_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

type lintJSON struct {
	Findings []struct {
		Analyzer string `json:"analyzer"`
		File     string `json:"file"`
		Line     int    `json:"line"`
	} `json:"findings"`
	TotalCount int            `json:"total_count"`
	Counts     map[string]int `json:"counts"`
}

var lintFiles = map[string]string{
	"go.mod":  "module example.com/lint\n\ngo 1.22\n",
	"a/a.go":  "package a\n\nfunc F() (*int, error) {\n\tif err := g(); err != nil {\n\t\treturn nil, err\n\t}\n\treturn nil, nil\n}\n\nfunc g() error { return nil }\n",
	"b/b.go":  "package b\n\nfunc F() (*int, error) {\n\treturn nil, nil\n}\n",
	"a/ok.go": "package a\n\nfunc two(a, b int) {}\n",
}

func TestLint_RunsTheRegistryAndNarrowsByAnalyzerAndPackage(t *testing.T) {
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, lintFiles))
	defer sess.Close()

	tests := map[string]struct {
		args map[string]any
		want map[string]int
	}{
		"all":         {nil, map[string]int{"errorwrap": 1, "ifinit": 1, "nilnil": 2}},
		"by analyzer": {map[string]any{"analyzers": []string{"nilnil"}}, map[string]int{"nilnil": 2}},
		"by package":  {map[string]any{"package": "example.com/lint/b"}, map[string]int{"nilnil": 1}},
		"thresholds":  {map[string]any{"analyzers": []string{"paramcount", "resultcount"}, "max_params": 1, "max_results": 1}, map[string]int{"paramcount": 1, "resultcount": 2}},
		"none found":  {map[string]any{"analyzers": []string{"envbool"}}, map[string]int{}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var out lintJSON

			err := json.Unmarshal([]byte(errText(callTool(t, sess, "lint", tt.args))), &out)
			if err != nil {
				t.Fatal(err)
			}

			total := 0
			for _, n := range tt.want {
				total += n
			}

			if !reflect.DeepEqual(out.Counts, tt.want) || out.TotalCount != total || len(out.Findings) != total {
				t.Fatalf("got %+v, want counts %v", out, tt.want)
			}

			for i, f := range out.Findings {
				if f.Line == 0 || (i > 0 && f.File < out.Findings[i-1].File) {
					t.Errorf("findings not positioned and ordered by file: %+v", out.Findings)
				}
			}
		})
	}
}

func TestLint_UnknownAnalyzerListsTheValidNames(t *testing.T) {
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, lintFiles))
	defer sess.Close()

	res := callTool(t, sess, "lint", map[string]any{"analyzers": []string{"nosuch"}})
	if !res.IsError || !strings.Contains(errText(res), "nilnil") {
		t.Fatalf("got %s, want an error naming the valid analyzers", errText(res))
	}
}

func TestLint_RenameHintsAreCallsThatSucceed(t *testing.T) {
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, map[string]string{
		"go.mod":      "module example.com/lint\n\ngo 1.22\n",
		"a/a.go":      "package a\n\ntype Store interface{ GetSize() int }\n\ntype Mem struct{}\n\nfunc (Mem) GetSize() int { return 0 }\nfunc (Mem) GetCap() int { return 0 }\n",
		"a/a_test.go": "package a\n\ntype fake struct{}\n\nfunc (fake) GetFake() int { return 0 }\n",
	}))
	defer sess.Close()

	out := callJSON(t, sess, "lint", map[string]any{"analyzers": []string{"getterprefix"}})

	findings := out["findings"].([]any)
	if len(findings) != 3 {
		t.Fatalf("got %v, want findings for GetSize, GetCap and GetFake", findings)
	}

	for _, f := range findings {
		_, hint, _ := strings.Cut(f.(map[string]any)["message"].(string), "rename_method ")

		var args map[string]any

		err := json.Unmarshal([]byte(hint), &args)
		if err != nil {
			t.Fatalf("%v: %v", f, err)
		}

		res := callTool(t, sess, "rename_method", args)
		if res.IsError {
			t.Errorf("rename_method %v: %s", args, errText(res))
		}
	}
}
