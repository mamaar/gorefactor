package tests_test

import (
	"reflect"
	"testing"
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
