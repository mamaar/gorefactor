package tests_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

// FI implements os.FileInfo, an alias of an interface of io/fs, which the package
// does not import.
const fileInfoSource = `package p

import (
	"os"
	"time"
)

type FI struct{}

func (FI) Name() string       { return "" }
func (FI) Size() int64        { return 0 }
func (FI) Mode() os.FileMode  { return 0 }
func (FI) ModTime() time.Time { return time.Time{} }
func (FI) IsDir() bool        { return false }
func (FI) Sys() any           { return nil }
`

func TestAliasedInterface_RefactoringsKeepTheImplementation(t *testing.T) {
	for name, tc := range map[string]struct {
		tool string
		args map[string]any
	}{
		"rename_method":                  {"rename_method", map[string]any{"type_name": "FI", "method_name": "Size", "new_method_name": "Len", "dry_run": true}},
		"add_context_parameter":          {"add_context_parameter", map[string]any{"function_name": "FI.Size", "source_file": "p/p.go", "dry_run": true}},
		"add_context_parameter threaded": {"add_context_parameter", map[string]any{"function_name": "FI.Size", "source_file": "p/p.go", "thread": true, "dry_run": true}},
		"safe_delete":                    {"safe_delete", map[string]any{"symbol": "FI.Size", "source_file": "p/p.go", "propagate": true, "dry_run": true}},
	} {
		t.Run(name, func(t *testing.T) {
			sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, map[string]string{"p/p.go": fileInfoSource}))
			defer sess.Close()

			res, text := sdCall(t, sess, tc.tool, tc.args)
			if !res.IsError || !strings.Contains(text, "FileInfo") {
				t.Errorf("want a refusal naming FileInfo, got %s", text)
			}
		})
	}
}

func TestAliasedInterface_IsFoundByTheQueries(t *testing.T) {
	files := func() map[string]string {
		return map[string]string{"p/p.go": fileInfoSource + "\nfunc use(i os.FileInfo) int64 { return i.Size() }\n"}
	}

	out, errMsg := findImplementations(t, files(), map[string]any{"type": "FI"})
	if errMsg != "" {
		t.Fatal(errMsg)
	}

	got := entryNames(t, out, "interfaces")
	if !slices.Contains(got, "FileInfo") {
		t.Errorf("interfaces of FI = %q, want FileInfo among them", got)
	}

	calls, errMsg := callHierarchy(t, files(), map[string]any{"symbol": "FI.Size", "direction": "incoming"})
	if errMsg != "" {
		t.Fatal(errMsg)
	}

	if len(calls) != 1 || !strings.Contains(calls[0], " use ") {
		t.Errorf("incoming calls of FI.Size = %q", calls)
	}
}

func TestFindImplementations_TakesTheNameOfAnAlias(t *testing.T) {
	files := func() map[string]string {
		return map[string]string{
			"a/a.go": "package a\n\ntype Store interface{ Save() }\n\ntype Mem struct{}\n\nfunc (Mem) Save() {}\n",
			"b/b.go": "package b\n\nimport \"example.com/fimpl/a\"\n\ntype (\n\tStore = a.Store\n\tSaver = a.Store\n\tMemory = a.Mem\n)\n",
		}
	}

	// Saver is only an alias; Store is one declaration and an alias of it.
	for _, name := range []string{"Saver", "Store"} {
		out, errMsg := findImplementations(t, files(), map[string]any{"type": name})
		if errMsg != "" {
			t.Fatal(errMsg)
		}

		if got := entryNames(t, out, "implementations"); !slices.Equal(got, []string{"Mem"}) {
			t.Errorf("implementations of %s = %q", name, got)
		}
	}

	out, errMsg := findImplementations(t, files(), map[string]any{"type": "Memory"})
	if errMsg != "" {
		t.Fatal(errMsg)
	}

	if got := entryNames(t, out, "interfaces"); !slices.Equal(got, []string{"Store"}) {
		t.Errorf("interfaces of Memory = %q", got)
	}
}

func TestLint_AnAliasedExternalTypeIsAnImplementation(t *testing.T) {
	sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, map[string]string{
		"p/p.go": `package p

import "os"

// os.FileMode, an alias of a type of io/fs, implements this too.
type mode interface {
	IsDir() bool
	IsRegular() bool
}

type sole interface{ only() }

type mine struct{}

func (mine) IsDir() bool     { return false }
func (mine) IsRegular() bool { return os.DevNull == "" }
func (mine) only()           {}

var (
	_ mode = mine{}
	_ sole = mine{}
)
`,
	}))
	defer sess.Close()

	_, text := sdCall(t, sess, "lint", map[string]any{"analyzers": []string{"singleimpliface"}})
	if !strings.Contains(text, "sole") || strings.Contains(text, "interface mode") {
		t.Errorf("want sole reported and mode not, got %s", text)
	}
}
