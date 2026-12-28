package tests_test

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

// requiredArgs holds what the tools that look up a symbol need besides the
// package. Their error may name the symbol instead.
var requiredArgs = map[string]map[string]any{
	"analyze_symbol":       {"symbol": "F"},
	"call_hierarchy":       {"symbol": "F", "direction": "incoming"},
	"call_graph":           {"symbol": "F", "direction": "callers"},
	"extract_interface":    {"source_struct": "S", "interface_name": "I", "methods": []string{"M"}},
	"field_usage":          {"type": "S"},
	"find_implementations": {"type": "I"},
	"implement_interface":  {"type": "S", "interface": "error"},
	"function_summary":     {"symbol": "F"},
	"object_mutations":     {"type": "S"},
	"rename_field":         {"type_name": "S", "field_name": "A", "new_field_name": "B"},
	"rename_method":        {"type_name": "S", "method_name": "M", "new_method_name": "N"},
	"rename_package":       {"new_package_name": "q"},
	"rename_symbol":        {"symbol": "F", "new_name": "G"},
	"value_flow":           {"symbol": "F", "value": "xs"},
}

func TestUnknownPackageIsAnErrorInEveryTool(t *testing.T) {
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, map[string]string{
		"a/a.go": "package a\n\ntype I interface{ M() }\n\ntype S struct{ A int }\n\nfunc (S) M() {}\n\nfunc F(xs ...int) {}\n",
	}))
	defer sess.Close()

	tools, err := sess.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	checked := 0

	for _, tool := range tools.Tools {
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}

		var schema struct {
			Properties map[string]any `json:"properties"`
		}

		err = json.Unmarshal(raw, &schema)
		if err != nil {
			t.Fatal(err)
		}

		for _, param := range []string{"package", "package_path"} {
			_, ok := schema.Properties[param]
			if !ok || tool.Name == "mutation_report" { // needs a job: TestMutation_RunReportIgnore
				continue
			}

			checked++

			t.Run(tool.Name, func(t *testing.T) {
				args := map[string]any{param: "nosuch"}
				maps.Copy(args, requiredArgs[tool.Name])

				res := callTool(t, sess, tool.Name, args)
				named := requiredArgs[tool.Name] != nil || strings.Contains(errText(res), "nosuch")

				if !res.IsError || !named {
					t.Errorf("got %s, want an error naming the package", errText(res))
				}
			})
		}
	}

	if checked < 30 {
		t.Errorf("checked %d tools, want the detectors, fixers and renames", checked)
	}
}

func TestPackageOnlyUnderAnotherConfiguration(t *testing.T) {
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, map[string]string{
		"a/a.go":         "package a\n",
		"w/w_windows.go": "package w\n\nfunc F(xs ...int) error { return nil }\n",
		"v/v_windows.go": "package v\n\nvar X int\n",
	}))
	defer sess.Close()

	for tool, want := range map[string]float64{"detect_variadics": 1, "detect_unused_params": 1, "detect_always_nil_errors": 1} {
		for _, pkg := range []string{"w", "example.com/threadmcp/w"} {
			if got := callJSON(t, sess, tool, map[string]any{"package": pkg})["total_count"]; got != want {
				t.Errorf("%s in %s found %v, want %v", tool, pkg, got, want)
			}
		}

		if got := callJSON(t, sess, tool, map[string]any{"package": "v"})["total_count"]; got != 0.0 {
			t.Errorf("%s in a package without functions found %v", tool, got)
		}
	}

	// The analyzers see the default configuration only, so no findings would be a false all-clear.
	res := callTool(t, sess, "complexity", map[string]any{"package": "w"})
	if !res.IsError || !strings.Contains(errText(res), "default build configuration") {
		t.Errorf("complexity = %s, want an error naming the configuration", errText(res))
	}
}

func TestDetectorsDoNotPanicOnAModuleWithoutGoFiles(t *testing.T) {
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, map[string]string{}))
	defer sess.Close()

	for _, tool := range []string{"detect_variadics", "detect_unused_params", "detect_always_nil_errors", "complexity"} {
		callTool(t, sess, tool, map[string]any{}) // fails the test on a panic
	}
}
