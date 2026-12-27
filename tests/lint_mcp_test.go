package tests_test

import (
	"encoding/json"
	"go/build"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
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
		"all":         {nil, map[string]int{"errorwrap": 1, "ifinit": 1, "nilnil": 2, "unused": 1, "unusedexport": 2, "unusedparam": 2, "wsl_v5": 1}},
		"by analyzer": {map[string]any{"analyzers": []string{"nilnil"}}, map[string]int{"nilnil": 2}},
		"by package":  {map[string]any{"package": "example.com/lint/b"}, map[string]int{"nilnil": 1, "unusedexport": 1}},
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

var toolCall = regexp.MustCompile(`with (\w+) ({.*})$`)

func TestLint_HintsAreCallsThatSucceed(t *testing.T) {
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, map[string]string{
		"go.mod": "module example.com/lint\n\ngo 1.22\n",
		"a/a.go": `package a

type Store interface{ GetSize() int }

type Mem struct{}

func (Mem) GetSize() int { return 0 }

func (Mem) GetCap() int { return 0 }

func (Mem) Gone() {}

func Dead() {}

func Unread(a, b int) int { return a }

func Free(a int) int { return a }

type Doer interface{ Do(n int) }

func (Mem) Do(n int) {}
`,
		"a/a_test.go": "package a\n\ntype fake struct{}\n\nfunc (fake) GetFake() int { return 0 }\n",
		"b/b.go": `package b

import "example.com/lint/a"

func use(s a.Store, d a.Doer) int {
	d.Do(1)

	return s.GetSize() + a.Mem{}.GetCap() + a.Unread(1, 2) + a.Free(3)
}

func init() { use(a.Mem{}, a.Mem{}) }
`,
	}))
	defer sess.Close()

	out := callJSON(t, sess, "lint", map[string]any{})
	tools := make(map[string]int)

	for _, f := range out["findings"].([]any) {
		call := toolCall.FindStringSubmatch(f.(map[string]any)["message"].(string))
		if call == nil {
			continue
		}

		tools[call[1]]++

		var args map[string]any

		err := json.Unmarshal([]byte(call[2]), &args)
		if err != nil {
			t.Fatalf("%v: %v", f, err)
		}

		args["dry_run"] = true

		res := callTool(t, sess, call[1], args)
		if res.IsError || strings.Contains(errText(res), `"success": false`) {
			t.Errorf("%s: %s", call[0], errText(res))
		}
	}

	want := map[string]int{"rename_method": 3, "safe_delete": 2, "change_signature": 2, "move_symbol": 4}
	if !reflect.DeepEqual(tools, want) {
		t.Errorf("hints call %v, want %v in %v", tools, want, out["findings"])
	}
}

func TestLint_ModuleRulesSeeEditsOfOtherPackages(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"go.mod": "module example.com/lint\n\ngo 1.22\n",
		"a/a.go": "package a\n\nfunc F() {}\n",
		"b/b.go": "package b\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	args := map[string]any{"analyzers": []string{"unusedexport"}, "package": "example.com/lint/a"}
	if got := callJSON(t, sess, "lint", args)["total_count"]; got != 1.0 {
		t.Fatalf("got %v findings, want F", got)
	}

	b := filepath.Join(dir, "b/b.go")

	err := os.WriteFile(b, []byte("package b\n\nimport \"example.com/lint/a\"\n\nfunc init() { a.F() }\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	callJSON(t, sess, "touch", map[string]any{"files": []string{b}})

	if got := callJSON(t, sess, "lint", args)["total_count"]; got != 0.0 {
		t.Errorf("got %v findings after b uses F, want none", got)
	}
}

func TestLint_ReportsVetFindingsAndRefusesAnalyzersThatNeedFacts(t *testing.T) {
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, map[string]string{
		"go.mod": "module example.com/lint\n\ngo 1.22\n",
		"a/a.go": "package a\n\nfunc init() {\n\tx := 0\n\tx = x\n\t_ = x\n}\n",
	}))
	defer sess.Close()

	out := callJSON(t, sess, "lint", map[string]any{"analyzers": []string{"assign"}})
	if out["total_count"] != 1.0 {
		t.Errorf("got %v, want the self-assignment", out)
	}

	res := callTool(t, sess, "lint", map[string]any{"analyzers": []string{"printf"}})
	if !res.IsError || !strings.Contains(errText(res), `unknown analyzer "printf"`) {
		t.Errorf("got %s, want printf refused", errText(res))
	}
}

// atomictypes must not rewrite a variable that a file it cannot see uses.
func TestLint_SeesFilesTheBuildLeavesOutAsTheyChange(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"go.mod": "module example.com/lint\n\ngo 1.24\n",
		"a/a.go": "package a\n\nimport \"sync/atomic\"\n\nvar count int32\n\nfunc add() { atomic.AddInt32(&count, 1) }\n",
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	args := map[string]any{"analyzers": []string{"atomictypes"}}
	if got := callJSON(t, sess, "lint", args)["total_count"]; got != 1.0 {
		t.Fatalf("got %v findings, want count", got)
	}

	other := filepath.Join(dir, "a/b_plan9.go")

	err := os.WriteFile(other, []byte("package a\n\nimport \"sync/atomic\"\n\nfunc more() { atomic.AddInt32(&count, 1) }\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	callJSON(t, sess, "touch", map[string]any{"files": []string{other}})

	if got := callJSON(t, sess, "lint", args)["total_count"]; got != 0.0 {
		t.Errorf("got %v findings with b_plan9.go using count, want none", got)
	}
}

func TestLint_ACgoPackageDoesNotCostTheOthers(t *testing.T) {
	if !build.Default.CgoEnabled {
		t.Skip("cgo is off")
	}

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, map[string]string{
		"go.mod": "module example.com/c\n\ngo 1.24\n",
		"c/c.go": `package c

// static int one(void) { return 1; }
import "C"

func Count(limit int) (n int) {
	for i := 0; i < limit; i++ {
		n += int(C.one())
	}

	return n
}

func Loud(loud bool) {}
`,
		"p/p.go": "package p\n\nfunc F(n int) {\n\tfor i := 0; i < n; i++ {\n\t}\n}\n",
	}))
	defer sess.Close()

	text := errText(callTool(t, sess, "lint", map[string]any{"analyzers": []string{"intrange", "unused", "boolparam"}}))

	var out struct {
		Counts   map[string]int `json:"counts"`
		Skipped  []string       `json:"skipped_packages"`
		Failures []string       `json:"failures"`
	}

	err := json.Unmarshal([]byte(text), &out)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]int{"intrange": 1, "boolparam": 1}
	if !reflect.DeepEqual(out.Counts, want) || !slices.Equal(out.Skipped, []string{"example.com/c/c"}) || len(out.Failures) != 0 {
		t.Errorf("got %s", text)
	}
}
