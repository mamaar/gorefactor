package tests_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestRename_RefusesKeywordsAndBlank(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/a.go": "package p\n\ntype T struct{ F int }\n\nfunc (T) M() {}\n\nfunc G() {}\n",
	})

	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	defer sess.Close()

	for _, newName := range []string{"func", "_"} {
		for tool, args := range map[string]map[string]any{
			"rename_symbol": {"symbol": "G", "new_name": newName},
			"rename_field":  {"type_name": "T", "field_name": "F", "new_field_name": newName},
			"rename_method": {"type_name": "T", "method_name": "M", "new_method_name": newName},
		} {
			res, err := sess.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: tool, Arguments: args})
			if err != nil {
				t.Fatal(err)
			}

			if !res.IsError {
				t.Errorf("%s to %q was made", tool, newName)
			}
		}
	}

	goVets(t, dir, "")
}

func TestRenameMethod_CalledThroughAnUnnamedInterface(t *testing.T) {
	for name, caller := range map[string]string{
		"passed":      "func call(i interface{ M() }) { i.M() }\n\nfunc use() { call(T{}) }\n",
		"asserted":    "func use(x any) { x.(interface{ M() }).M() }\n",
		"type switch": "func use(x any) {\n\tswitch v := x.(type) {\n\tcase interface{ M() }:\n\t\tv.M()\n\t}\n}\n",
		"a variable":  "var v interface{ M() } = T{}\n\nfunc use() { v.M() }\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeInlineWorkspace(t, map[string]string{
				"p/a.go": "package p\n\ntype T struct{}\n\nfunc (T) M() {}\n",
				"p/b.go": "package p\n\n" + caller,
			})

			sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
			defer sess.Close()

			res, err := sess.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: "rename_method", Arguments: map[string]any{
				"type_name": "T", "method_name": "M", "new_method_name": "N",
			}})
			if err != nil {
				t.Fatal(err)
			}

			if !res.IsError {
				b, err := os.ReadFile(filepath.Join(dir, "p", "b.go"))
				if err != nil || strings.Contains(string(b), "M()") {
					t.Errorf("a call of M was left behind (%v):\n%s", err, b)
				}
			}

			goVets(t, dir, "")
		})
	}
}

func TestRenameField_OfAStructThatUnnamedStructValuesPassTo(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/a.go": "package p\n\ntype T struct{ name int }\n\nvar a struct{ name int }\n\nvar b T = a\n",
	})

	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	defer sess.Close()

	callJSON(t, sess, "rename_field", map[string]any{"type_name": "T", "field_name": "name", "new_field_name": "title"})

	assertFileContains(t, dir, "p/a.go", "var a struct{ title int }")
	goVets(t, dir, "")
}

func TestRename_RefusesNamesThatClash(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"p/a.go": "package p\n\nimport \"log\"\n\ntype printer interface{ Print(...any) }\n\nvar _ printer = log.Default()\n\n" +
			"type Inner struct{}\n\nfunc (Inner) Hello() {}\n\ntype Outer struct {\n\tInner\n\tName string\n}\n\n" +
			"func G() int { return len(\"\") }\n",
	})

	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	defer sess.Close()

	for name, call := range map[string]mcpsdk.CallToolParams{
		"a builtin in use": {Name: "rename_symbol", Arguments: map[string]any{"symbol": "G", "new_name": "len"}},
		"an embedded type": {Name: "rename_symbol", Arguments: map[string]any{"symbol": "Inner", "new_name": "Name"}},
		"a method": {Name: "rename_method", Arguments: map[string]any{
			"type_name": "Inner", "method_name": "Hello", "new_method_name": "Name",
		}},
		"an outside implementer": {Name: "rename_method", Arguments: map[string]any{
			"type_name": "printer", "method_name": "Print", "new_method_name": "Write",
		}},
		"package main": {Name: "rename_package", Arguments: map[string]any{"package_path": "p", "new_package_name": "main"}},
	} {
		res, err := sess.CallTool(t.Context(), &call)
		if err != nil {
			t.Fatal(err)
		}

		if !res.IsError {
			t.Errorf("%s: renamed", name)
		}
	}

	goVets(t, dir, "")
}
