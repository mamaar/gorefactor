package tests_test

import (
	"reflect"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestUnused_CgoExportedFunctionKeepsWhatItReaches(t *testing.T) {
	out, _ := callUnused(t, map[string]any{"include_exported": true}, map[string]string{
		"p/f.go": "package p\n\nimport \"C\"\n\n//export DoNative\nfunc DoNative() { handle() }\n\n//export lower\nfunc lower() {}\n\nfunc handle() {}\n\nfunc dead() {}\n",
	})

	got := declarations(out.Unused)
	if !reflect.DeepEqual(got, []string{"f.go:dead"}) {
		t.Errorf("unused = %v, want only dead", got)
	}
}

func TestUnused_RootPackageExportsKeepWhatTheyReach(t *testing.T) {
	out, _ := callUnused(t, map[string]any{"include_exported": true, "root_packages": []string{"bound"}}, map[string]string{
		"bound/b.go": "package bound\n\ntype Kit struct{}\n\nfunc NewKit() *Kit { return &Kit{} }\n\nfunc (k *Kit) Start() { helper() }\n\nfunc helper() {}\n\nfunc dead() {}\n",
		"other/o.go": "package other\n\nfunc Exported() {}\n",
	})

	got := declarations(out.Unused)
	if !reflect.DeepEqual(got, []string{"b.go:dead", "o.go:Exported"}) {
		t.Errorf("unused = %v, want dead and other's Exported", got)
	}
}

func TestUnused_UnknownRootPackageIsRefused(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{"p/f.go": "package p\n"})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	res, err := sess.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: "unused", Arguments: map[string]any{"root_packages": []string{"nope"}}})
	if err != nil || !res.IsError {
		t.Fatalf("unused with unknown root package: err %v, result %s; want a tool error", err, errText(res))
	}
}
