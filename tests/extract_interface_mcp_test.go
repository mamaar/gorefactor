package tests_test

import (
	"go/format"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

const clockSrc = `package clock

import "time"

type Item struct{}

type Clock struct{}

func (c *Clock) Add(d time.Duration, items ...Item) (time.Time, error) { return time.Now().Add(d), nil }
`

func extractInterface(t *testing.T, files map[string]string, args map[string]any) (string, *mcpsdk.CallToolResult) {
	t.Helper()

	files["go.mod"] = "module example.com/x\n\ngo 1.24\n"
	dir := writeInlineWorkspace(t, files)

	sess := mcptest.Dial(t.Context(), t, mcpTransport(), dir)
	defer sess.Close()

	res, err := sess.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: "extract_interface", Arguments: args})
	if err != nil {
		t.Fatalf("extract_interface: %v", err)
	}

	return dir, res
}

// Each case asserts with an added file that the struct satisfies the interface.
func TestExtractInterface_StructSatisfiesResult(t *testing.T) {
	const useClock = "package use\n\nimport (\n\t\"example.com/x/clock\"\n\t\"example.com/x/ports\"\n)\n\nvar _ ports.Adder = (*clock.Clock)(nil)\n"

	tests := []struct {
		name   string
		files  map[string]string
		args   map[string]any
		file   string // the file that declares the interface
		assert string
	}{
		{
			name:   "new package by relative path",
			files:  map[string]string{"clock/c.go": clockSrc},
			args:   map[string]any{"source_struct": "Clock", "interface_name": "Adder", "methods": []string{"Add"}, "target_package": "ports"},
			file:   "ports/interfaces.go",
			assert: useClock,
		},
		{
			name:   "new package by import path",
			files:  map[string]string{"clock/c.go": clockSrc},
			args:   map[string]any{"source_struct": "Clock", "interface_name": "Adder", "methods": []string{"Add"}, "target_package": "example.com/x/ports"},
			file:   "ports/interfaces.go",
			assert: useClock,
		},
		{
			name: "existing package that declares an import's name",
			files: map[string]string{
				"clock/c.go": clockSrc,
				"ports/p.go": "package ports\n\nvar time = 1\n\nvar _ = time\n",
			},
			args:   map[string]any{"source_struct": "Clock", "interface_name": "Adder", "methods": []string{"Add"}, "target_package": "ports"},
			file:   "ports/interfaces.go",
			assert: useClock,
		},
		{
			name: "existing interfaces.go",
			files: map[string]string{
				"clock/c.go":          clockSrc,
				"ports/interfaces.go": "package ports\n\nimport tm \"time\"\n\ntype Nower interface{ Now() tm.Time }",
			},
			args:   map[string]any{"source_struct": "Clock", "interface_name": "Adder", "methods": []string{"Add"}, "target_package": "ports"},
			file:   "ports/interfaces.go",
			assert: useClock,
		},
		{
			name: "packages of one name",
			files: map[string]string{
				"a/util/u.go": "package util\n\ntype T struct{}\n",
				"b/util/u.go": "package util\n\ntype T struct{}\n",
				"s/s.go":      "package s\n\nimport (\n\t\"example.com/x/a/util\"\n\tbutil \"example.com/x/b/util\"\n)\n\ntype S struct{}\n\nfunc (S) Do(util.T) butil.T { return butil.T{} }\n",
			},
			args:   map[string]any{"source_struct": "S", "interface_name": "Doer", "methods": []string{"Do"}, "target_package": "ports"},
			file:   "ports/interfaces.go",
			assert: "package use\n\nimport (\n\t\"example.com/x/ports\"\n\t\"example.com/x/s\"\n)\n\nvar _ ports.Doer = s.S{}\n",
		},
		{
			name: "struct named in several packages, package given",
			files: map[string]string{
				"a/s.go": "package a\n\ntype Store struct{}\n\nfunc (Store) Load() string { return \"\" }\n",
				"b/s.go": "package b\n\ntype Store struct{}\n\nfunc (Store) Load() int { return 0 }\n",
			},
			args:   map[string]any{"source_struct": "Store", "interface_name": "Loader", "methods": []string{"Load"}, "package": "b"},
			file:   "b/interfaces.go",
			assert: "package use\n\nimport \"example.com/x/b\"\n\nvar _ b.Loader = b.Store{}\n",
		},
		{
			name: "promoted method",
			files: map[string]string{
				"a/s.go": "package a\n\ntype base struct{}\n\nfunc (*base) Load() string { return \"\" }\n\ntype Store struct{ *base }\n",
			},
			args:   map[string]any{"source_struct": "Store", "interface_name": "Loader", "methods": []string{"Load"}},
			file:   "a/interfaces.go",
			assert: "package use\n\nimport \"example.com/x/a\"\n\nvar _ a.Loader = a.Store{}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, res := extractInterface(t, tt.files, tt.args)
			if res.IsError {
				t.Fatal(errText(res))
			}

			name := tt.args["interface_name"].(string)
			assertFileContains(t, dir, tt.file, "type "+name+" interface {")

			got, err := os.ReadFile(filepath.Join(dir, tt.file))
			if err != nil {
				t.Fatal(err)
			}

			formatted, err := format.Source(got)
			if err != nil || string(formatted) != string(got) {
				t.Errorf("result is not gofmt'ed (%v):\n%s", err, got)
			}

			mustWrite(t, filepath.Join(dir, "use", "use.go"), tt.assert)
			mustBuild(t, dir)
		})
	}
}

func TestExtractInterface_RefusalWritesNothing(t *testing.T) {
	store := "package a\n\ntype item struct{}\n\ntype Store struct{}\n\nfunc (Store) Load() string { return \"\" }\n\nfunc (Store) Item() item { return item{} }\n\nfunc (Store) load() {}\n\nvar _ = Store.load\n"
	args := func(method, target string) map[string]any {
		return map[string]any{"source_struct": "Store", "interface_name": "Loader", "methods": []string{method}, "target_package": target}
	}

	tests := []struct {
		name  string
		files map[string]string
		args  map[string]any
		want  string
	}{
		{"unknown struct", map[string]string{"b/b.go": "package b\n"}, args("Load", ""), "struct not found: Store"},
		{"unknown method", map[string]string{"a/a.go": store}, args("Save", ""), "method Save not found on struct Store"},
		{"struct in several packages", map[string]string{"a/a.go": store, "b/b.go": strings.Replace(store, "package a", "package b", 1)}, args("Load", ""), "several packages, pass package: a, b"},
		{"name already declared", map[string]string{"a/a.go": store, "p/p.go": "package p\n\ntype Loader int\n"}, args("Load", "p"), "Loader is already declared in p"},
		{"unexported type of another package", map[string]string{"a/a.go": store}, args("Item", "p"), "unexported a.item"},
		{"unexported method in another package", map[string]string{"a/a.go": store}, args("load", "p"), "load is unexported"},
		{
			"import cycle",
			map[string]string{
				"a/a.go": "package a\n\nimport \"example.com/x/p\"\n\ntype T struct{ p.P }\n\ntype Store struct{}\n\nfunc (Store) Load() T { return T{} }\n",
				"p/p.go": "package p\n\ntype P struct{}\n",
			},
			args("Load", "p"), "import cycle: p -> a -> p",
		},
		{
			"internal package",
			map[string]string{
				"a/internal/i/i.go": "package i\n\ntype T struct{}\n",
				"a/a.go":            "package a\n\nimport \"example.com/x/a/internal/i\"\n\ntype Store struct{}\n\nfunc (Store) Load() i.T { return i.T{} }\n",
			},
			args("Load", "p"), "internal package example.com/x/a/internal/i",
		},
		{
			"type of a main package",
			map[string]string{"main.go": "package main\n\ntype T struct{}\n\ntype Store struct{}\n\nfunc (Store) Load() T { return T{} }\n\nfunc main() {}\n"},
			args("Load", "p"), "main package",
		},
		{
			"generic struct",
			map[string]string{"a/a.go": "package a\n\ntype Store[T any] struct{ v T }\n\nfunc (s Store[T]) Load() T { return s.v }\n"},
			args("Load", ""), "generic",
		},
		{
			"interfaces.go outside the default build configuration",
			map[string]string{"a/a.go": store, "a/interfaces.go": "//go:build ignore\n\npackage a\n"},
			args("Load", ""), "interfaces.go",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, res := extractInterface(t, tt.files, tt.args)
			if !res.IsError || !strings.Contains(errText(res), tt.want) {
				t.Errorf("want a refusal containing %q, got %s", tt.want, errText(res))
			}

			if got, want := outputFiles(t, dir), slices.DeleteFunc(slices.Sorted(maps.Keys(tt.files)), func(f string) bool { return f == "go.mod" }); !slices.Equal(got, want) {
				t.Errorf("files are %v, want %v", got, want)
			}

			for rel, want := range tt.files {
				got, err := os.ReadFile(filepath.Join(dir, rel))
				if err != nil || string(got) != want {
					t.Errorf("%s changed (%v):\n%s", rel, err, got)
				}
			}
		})
	}
}
