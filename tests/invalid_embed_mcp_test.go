package tests_test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

const invalidEmbedSource = `package p

type Store interface{ Save() }

type Problem interface{ Error() string }

type ByValue struct{ Undefined }

type ByPointer struct{ *Undefined }

type Deeper struct{ ByValue }

// Own declares what Store asks for, whatever Undefined has.
type Own struct{ Undefined }

func (*Own) Save() {}
`

func TestFindImplementations_ATypeEmbeddingAnUndefinedOneHasOnlyTheMethodsFound(t *testing.T) {
	files := func() map[string]string { return map[string]string{"p/p.go": invalidEmbedSource} }

	out, errMsg := findImplementations(t, files(), map[string]any{"type": "Store"})
	if errMsg != "" {
		t.Fatal(errMsg)
	}

	if got := entryNames(t, out, "implementations"); !slices.Equal(got, []string{"*Own"}) {
		t.Errorf("implementations of Store = %q, want *Own only", got)
	}

	for _, name := range []string{"ByValue", "ByPointer", "Deeper"} {
		out, errMsg = findImplementations(t, files(), map[string]any{"type": name})
		if errMsg != "" {
			t.Fatal(errMsg)
		}

		if got := entryNames(t, out, "interfaces"); len(got) != 0 {
			t.Errorf("interfaces of %s = %q", name, got)
		}
	}

	out, errMsg = findImplementations(t, files(), map[string]any{"type": "Own"})
	if errMsg != "" {
		t.Fatal(errMsg)
	}

	if got := entryNames(t, out, "interfaces"); !slices.Equal(got, []string{"*Store"}) {
		t.Errorf("interfaces of Own = %q, want *Store only", got)
	}
}

// Own gets Load from a package that is not there yet.
const missingBaseSource = `package p

import "example.com/threadmcp/gen"

type Store interface {
	Save()
	Load()
}

type Own struct{ gen.Base }

func (Own) Save() {}

type Full struct{}

func (Full) Save() {}

func (Full) Load() {}

func Run(s Store) { s.Save() }

func Use() {
	Run(Own{})
	Run(Full{})
}
`

const missingBase = "package gen\n\ntype Base struct{}\n\nfunc (Base) Load() {}\n"

func TestRenameMethod_AnImplementerEmbeddingAnUnresolvedTypeIsRenamed(t *testing.T) {
	for _, typeName := range []string{"Store", "Own", "Full"} {
		t.Run(typeName, func(t *testing.T) {
			applyThenBuild(t, missingBaseSource, "rename_method",
				map[string]any{"type_name": typeName, "method_name": "Save", "new_method_name": "Keep"})
		})
	}
}

func TestAddContextParameter_AnImplementerEmbeddingAnUnresolvedTypeChangesToo(t *testing.T) {
	for _, mode := range []string{"propagate", "thread"} {
		t.Run(mode, func(t *testing.T) {
			applyThenBuild(t, missingBaseSource, "add_context_parameter",
				map[string]any{"function_name": "Own.Save", "source_file": "p/p.go", mode: true})
		})
	}
}

// Changing Own.Save alone would take Own out of Store.
func TestWritingTools_RefuseToChangeOnlyAPossibleImplementer(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"add_context_parameter", map[string]any{"function_name": "Own.Save", "source_file": "p/p.go"}, "Store.Save"},
		{"safe_delete", map[string]any{"symbol": "Own.Save", "source_file": "p/p.go"}, "Store"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			wantRefusal(t, map[string]string{"p/p.go": missingBaseSource}, tc.tool, tc.args, tc.want)
		})
	}
}

// Own may get the rest of sort.Interface from what it embeds.
func TestRenameMethod_RefusesAPossibleImplementerOfAnExternalInterface(t *testing.T) {
	wantRefusal(t, map[string]string{"p/p.go": `package p

import (
	"sort"

	"example.com/threadmcp/gen"
)

var _ = sort.Sort

type Own struct{ gen.Base }

func (Own) Len() int { return 0 }
`}, "rename_method", map[string]any{"type_name": "Own", "method_name": "Len", "new_method_name": "Size"}, "sort.Interface")
}

func TestMoveSymbol_RefusesToSplitAnInterfaceFromAPossibleImplementer(t *testing.T) {
	wantRefusal(t, map[string]string{"p/p.go": `package p

import "example.com/threadmcp/gen"

type shape interface {
	area()
	Name() string
}

type Own struct{ gen.Base }

func (Own) area() {}
`}, "move_symbol", map[string]any{"symbol": "Own", "from_package": "p", "to_package": "q"}, "unexported method")
}

func TestLint_APossibleImplementerKeepsAnInterfaceFromHavingOne(t *testing.T) {
	wantNoSoleImplementation(t, "package p\n\nimport \"example.com/threadmcp/gen\"\n\ntype Own struct{ gen.Base }\n\nfunc (Own) Save() {}\n")
}

// wantRefusal calls tool and expects an error containing want and no edit.
func wantRefusal(t *testing.T, files map[string]string, tool string, args map[string]any, want string) {
	t.Helper()

	dir := writeInlineWorkspace(t, files)
	before := readTree(t, dir)

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	res, text := sdCall(t, sess, tool, args)
	if !res.IsError || !strings.Contains(text, want) {
		t.Errorf("want a refusal naming %q, got error=%v:\n%s", want, res.IsError, text)
	}

	if after := readTree(t, dir); !maps.Equal(before, after) {
		t.Errorf("files changed: %v", after)
	}
}

// Error comes from a package that is not there yet, so Is, Unwrap and Matches
// may be what errors.Is calls.
const missingErrorSource = `package p

import "example.com/threadmcp/gen"

type NotFound struct{ gen.Base }

func (NotFound) Is(target error) bool { return target == nil }

func (NotFound) Unwrap() error { return nil }

type Other struct{ gen.Base }

func (Other) Matches(target error) bool { return false }
`

func TestWritingTools_RefuseStdErrorMethodsWhereErrorMayBeEmbedded(t *testing.T) {
	rename := func(typeName, method, to string) map[string]any {
		return map[string]any{"type_name": typeName, "method_name": method, "new_method_name": to}
	}

	for _, tc := range []struct {
		name, tool string
		args       map[string]any
	}{
		{"rename Is", "rename_method", rename("NotFound", "Is", "Like")},
		{"rename Unwrap", "rename_method", rename("NotFound", "Unwrap", "Cause")},
		{"rename to Is", "rename_method", rename("Other", "Matches", "Is")},
		{"context on Unwrap", "add_context_parameter", map[string]any{"function_name": "NotFound.Unwrap", "source_file": "p/p.go"}},
		{"thread into Unwrap", "add_context_parameter", map[string]any{"function_name": "NotFound.Unwrap", "source_file": "p/p.go", "thread": true}},
		{"change Is", "change_signature", map[string]any{
			"function_name": "NotFound.Is", "source_file": "p/p.go", "subcommand": "add_param", "default_value": "0",
			"params": []map[string]any{{"name": "target", "type": "error"}, {"name": "n", "type": "int"}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantRefusal(t, map[string]string{"p/p.go": missingErrorSource}, tc.tool, tc.args, "implement")
		})
	}
}

// applyThenBuild calls tool on source in p/p.go, adds the missing package and
// builds.
func applyThenBuild(t *testing.T, source, tool string, args map[string]any) {
	t.Helper()

	dir := writeInlineWorkspace(t, map[string]string{"p/p.go": source})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	callJSON(t, sess, tool, args)

	gen := filepath.Join(dir, "gen")

	err := os.MkdirAll(gen, 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(gen, "gen.go"), []byte(missingBase), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	goBuilds(t, dir, "")
}

// Deep's Load loses to the one gen.Base has, whatever conflicts in it.
func TestRenameMethod_ADeeperMemberDoesNotRuleOutAnImplementer(t *testing.T) {
	for name, mid := range map[string]string{
		"method":    "type Mid struct{ Deep }\n\ntype Deep struct{}\n\nfunc (Deep) Load(int) {}\n",
		"field":     "type Mid struct{ Deep }\n\ntype Deep struct{ Load int }\n",
		"ambiguous": "type Mid struct {\n\tA\n\tB\n}\n\ntype A struct{ Load int }\n\ntype B struct{ Load int }\n",
	} {
		source := strings.Replace(missingBaseSource, "type Own struct{ gen.Base }", "type Own struct {\n\tMid\n\tgen.Base\n}\n\n"+mid, 1)

		t.Run(name, func(t *testing.T) {
			applyThenBuild(t, source, "rename_method",
				map[string]any{"type_name": "Store", "method_name": "Save", "new_method_name": "Keep"})
		})
	}
}

const sealedSource = `package p

import "example.com/threadmcp/gen"

type Store interface {
	sealed()
	Load()
	Save()
}

type Own struct{ gen.Base }

func (Own) Save() {}

type Full struct{}

func (Full) sealed() {}

func (Full) Load() {}

func (Full) Save() {}

func Run(s Store) { s.Save() }

func Use() {
	var _ Own
	Run(Full{})
}
`

func TestRenameMethod_AnUnresolvedEmbedDoesNotKeepASealedInterfaceFromChanging(t *testing.T) {
	applyThenBuild(t, sealedSource, "rename_method",
		map[string]any{"type_name": "Store", "method_name": "Load", "new_method_name": "Read"})
}

// wantNoSoleImplementation lints Store and its one complete implementation,
// with p beside them, as lint skips the packages with type errors.
func wantNoSoleImplementation(t *testing.T, p string) {
	t.Helper()

	dir := writeInlineWorkspace(t, map[string]string{
		"s/s.go": "package s\n\ntype Store interface {\n\tSave()\n\tLoad()\n}\n\ntype Full struct{}\n\nfunc (Full) Save() {}\n\nfunc (Full) Load() {}\n\nfunc Run(s Store) { s.Save() }\n",
		"p/p.go": p,
	})

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	_, text := sdCall(t, sess, "lint", map[string]any{"analyzers": []string{"singleimpliface"}})
	if strings.Contains(text, "Store") {
		t.Errorf("Store is reported:\n%s", text)
	}
}

func TestLint_AnEmbedderThatDeclaresNothingKeepsAnInterfaceFromHavingOne(t *testing.T) {
	wantNoSoleImplementation(t, "package p\n\nimport \"example.com/threadmcp/gen\"\n\ntype Bare struct{ gen.Base }\n")
}

// Own's Load comes from a package that only one configuration builds.
func TestWritingTools_ATypeOneConfigurationResolvesIsNoReasonToRefuse(t *testing.T) {
	other := "windows"
	if runtime.GOOS == other {
		other = "linux"
	}

	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"rename_method", map[string]any{"type_name": "Store", "method_name": "Load", "new_method_name": "Read"}},
		{"add_context_parameter", map[string]any{"function_name": "Full.Load", "source_file": "p/p.go", "propagate": true}},
		{"add_context_parameter", map[string]any{"function_name": "Full.Load", "source_file": "p/p.go", "thread": true}},
		{"safe_delete", map[string]any{"symbol": "Store.Load", "source_file": "p/p.go", "propagate": true, "force": true}},
	} {
		t.Run(tc.tool+" "+fmt.Sprint(tc.args), func(t *testing.T) {
			dir := writeInlineWorkspace(t, map[string]string{
				"p/p.go":                            strings.ReplaceAll(missingBaseSource, "gen", "base"),
				"base/base_" + runtime.GOOS + ".go": "package base\n\ntype Base struct{}\n\nfunc (Base) Load() {}\n",
				"other/x_" + other + ".go":          "package other\n",
			})

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			callJSON(t, sess, tc.tool, tc.args)
			goBuilds(t, dir, "")
		})
	}
}

func TestRenameMethod_AnImplementerWhoseSealIsMissingIsRenamed(t *testing.T) {
	const node = "type Node interface {\n\tisNode()\n\tPos() int\n}\n\n"

	for name, tc := range map[string]struct {
		files map[string]string
		// missing is added after the change.
		path, missing string
	}{
		"supplied through another package": {
			files: map[string]string{
				"p/p.go": "package p\n\n" + node + "type Marker struct{}\n\nfunc (Marker) isNode() {}\n",
				"b/b.go": "package b\n\nimport (\n\t\"example.com/threadmcp/gen\"\n\t\"example.com/threadmcp/p\"\n)\n\ntype Own struct{ gen.Base }\n\nfunc (Own) Pos() int { return 0 }\n\nvar _ p.Node = Own{}\n",
			},
			path: "gen/gen.go", missing: "package gen\n\nimport \"example.com/threadmcp/p\"\n\ntype Base struct{ p.Marker }\n",
		},
		"a generic type of the same package": {
			files: map[string]string{
				"p/p.go": "package p\n\n" + node + "type Own struct{ Base[int] }\n\nfunc (Own) Pos() int { return 0 }\n\nvar _ Node = Own{}\n",
			},
			path: "p/base.go", missing: "package p\n\ntype Base[T any] struct{}\n\nfunc (Base[T]) isNode() {}\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeInlineWorkspace(t, tc.files)

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
			defer sess.Close()

			callJSON(t, sess, "rename_method", map[string]any{"type_name": "Node", "method_name": "Pos", "new_method_name": "At"})

			path := filepath.Join(dir, tc.path)

			err := os.MkdirAll(filepath.Dir(path), 0o755)
			if err != nil {
				t.Fatal(err)
			}

			err = os.WriteFile(path, []byte(tc.missing), 0o644)
			if err != nil {
				t.Fatal(err)
			}

			goBuilds(t, dir, "")
		})
	}
}
