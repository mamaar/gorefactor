package tests_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestAnalyzeDependencies_SuggestedMovesNameSymbolAndReferrers(t *testing.T) {
	dir := mbdWorkspace(t, nil)

	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "analyze_dependencies", map[string]any{"suggest_moves": true})

	moves, _ := out["suggested_moves"].([]any)
	if len(moves) != 1 {
		t.Fatalf("suggested_moves = %v, want one move", out["suggested_moves"])
	}

	raw, _ := json.Marshal(moves[0])
	for _, want := range []string{`"Shared"`, "threadmcp/src", "threadmcp/a", "threadmcp/b"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("move = %s, want it to mention %q", raw, want)
		}
	}

	if out["package_coupling"] == nil {
		t.Errorf("package_coupling missing from %v", out)
	}

	assertFileUnchanged(t, dir, "src/src.go", mbdSrc)
}

func TestAnalyzeDependencies_NoSharedSymbolsGivesEmptyList(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"a/a.go": "package a\n\nfunc A() int { return 1 }\n",
		"b/b.go": "package b\n\nfunc B() int { return 2 }\n",
	})

	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "analyze_dependencies", map[string]any{"suggest_moves": true, "detect_backwards": true})

	for _, key := range []string{"suggested_moves", "backwards_dependencies"} {
		list, ok := out[key].([]any)
		if !ok || len(list) != 0 {
			t.Errorf("%s = %#v, want an empty list", key, out[key])
		}
	}
}

func TestAnalyzeDependencies_FlagsGateTheirSections(t *testing.T) {
	dir := mbdWorkspace(t, nil)

	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "analyze_dependencies", map[string]any{})

	for _, key := range []string{"suggested_moves", "backwards_dependencies"} {
		_, ok := out[key]
		if ok {
			t.Errorf("%s present without its flag: %v", key, out[key])
		}
	}
}

func TestAnalyzeDependencies_InnerImportingOuterIsBackwardsDependency(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"domain/d.go":  "package domain\n\nimport \"example.com/threadmcp/handler\"\n\nfunc D() int { return handler.H() }\n",
		"handler/h.go": "package handler\n\nfunc H() int { return 1 }\n",
	})

	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "analyze_dependencies", map[string]any{"detect_backwards": true})

	deps, _ := out["backwards_dependencies"].([]any)
	if len(deps) != 1 {
		t.Fatalf("backwards_dependencies = %v, want one", out["backwards_dependencies"])
	}

	raw, _ := json.Marshal(deps[0])
	for _, want := range []string{"threadmcp/domain", "threadmcp/handler"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("dependency = %s, want it to mention %q", raw, want)
		}
	}
}

func TestAnalyzeDependencies_LayersComeFromWordsInTheWorkspacePath(t *testing.T) {
	tests := []struct {
		name, module, from, imports string
		want                        int
	}{
		{"module path names a layer", "example.com/api-service", "domain", "example.com/api-service/handler", 1},
		{"layer at the end of a word", "example.com/m", "model", "example.com/m/userhandler", 1},
		{"layer after a separator", "example.com/m", "core", "example.com/m/user_api", 1},
		{"layer inside another word", "example.com/m", "domain", "example.com/m/rapid", 0},
		{"inner layer inside another word", "example.com/m", "score", "example.com/m/handler", 0},
		{"package outside the workspace", "example.com/m", "domain", "net/http", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{
				"go.mod":             "module " + tt.module + "\n\ngo 1.21\n",
				tt.from + "/from.go": "package " + tt.from + "\n\nimport _ \"" + tt.imports + "\"\n",
			}

			to, local := strings.CutPrefix(tt.imports, tt.module+"/")
			if local {
				files[to+"/to.go"] = "package " + to + "\n"
			}

			sess := mcptest.Dial(t.Context(), t, mcpTransport(), writeInlineWorkspace(t, files))
			defer sess.Close()

			out := callJSON(t, sess, "analyze_dependencies", map[string]any{"detect_backwards": true})

			deps, _ := out["backwards_dependencies"].([]any)
			if len(deps) != tt.want {
				t.Errorf("backwards_dependencies = %v, want %d", deps, tt.want)
			}
		})
	}
}

func TestAnalyzeDependencies_CountsImportsAndSymbolsOfEveryConfig(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"a/a.go":         "package a\n\nfunc A() int { return 1 }\n",
		"a/a_windows.go": "package a\n\nimport \"example.com/threadmcp/b\"\n\nfunc W() int { return b.B() }\n",
		"a/a_linux.go":   "package a\n\nfunc L() int { return 1 }\n",
		"b/b.go":         "package b\n\nfunc B() int { return 1 }\n",
	})

	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "analyze_dependencies", map[string]any{})

	raw, _ := json.Marshal(out)
	var got struct {
		Coupling map[string]struct {
			Outgoing int `json:"outgoing_deps"`
			Incoming int `json:"incoming_deps"`
			Symbols  int `json:"symbol_count"`
		} `json:"package_coupling"`
		Graph struct {
			PackageImports map[string][]string
			PackageDeps    map[string][]string
		} `json:"dependency_graph"`
		Configs []string `json:"build_configs"`
	}

	err := json.Unmarshal(raw, &got)
	if err != nil {
		t.Fatal(err)
	}
	var aDir, bDir string

	for d := range got.Graph.PackageImports {
		if strings.HasSuffix(d, "/a") {
			aDir = d
		}
	}

	for d := range got.Coupling {
		if strings.HasSuffix(d, "/b") {
			bDir = d
		}
	}

	if !slices.Contains(got.Graph.PackageImports[aDir], "example.com/threadmcp/b") {
		t.Errorf("PackageImports[a] = %v, want the windows-only import", got.Graph.PackageImports[aDir])
	}

	if !slices.Contains(got.Graph.PackageDeps[aDir], bDir) {
		t.Errorf("PackageDeps[a] = %v, want %s", got.Graph.PackageDeps[aDir], bDir)
	}

	c := got.Coupling[bDir]
	if c.Incoming != 1 {
		t.Errorf("b incoming_deps = %d, want 1", c.Incoming)
	}

	c = got.Coupling[aDir]
	if c.Symbols != 3 || c.Outgoing != 1 {
		t.Errorf("a coupling = %+v, want 3 symbols and 1 outgoing", c)
	}

	if len(got.Configs) < 2 {
		t.Errorf("build_configs = %v, want several", got.Configs)
	}
}

func TestAnalyzeDependencies_CyclesAreObjectsNamingTheirConfigs(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"a/a.go":         "package a\n\nfunc A() int { return 1 }\n",
		"a/a_windows.go": "package a\n\nimport \"example.com/threadmcp/b\"\n\nfunc W() int { return b.B() }\n",
		"b/b.go":         "package b\n\nimport \"example.com/threadmcp/a\"\n\nfunc B() int { return a.A() }\n",
	})

	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "analyze_dependencies", map[string]any{})

	graph, _ := out["dependency_graph"].(map[string]any)

	cycles, _ := graph["ImportCycles"].([]any)
	if len(cycles) != 1 {
		t.Fatalf("ImportCycles = %v, want one", graph["ImportCycles"])
	}

	cycle, _ := cycles[0].(map[string]any)

	p, _ := cycle["packages"].([]any)
	if len(p) != 3 {
		t.Errorf("packages = %v, want a closed path of 3", cycle["packages"])
	}

	c, _ := cycle["configs"].([]any)
	if len(c) == 0 {
		t.Errorf("configs = %v, want the windows configuration", cycle["configs"])
	}

	tc, ok := graph["TestImportCycles"].([]any)
	if !ok || len(tc) != 0 {
		t.Errorf("TestImportCycles = %#v, want an empty list", graph["TestImportCycles"])
	}
}

func TestAnalyzeDependencies_ImportOnlyInTagFileIsInPackageImports(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"a/a.go":      "package a\n\nfunc A() int { return 1 }\n",
		"a/a_tagx.go": "//go:build tagx\n\npackage a\n\nimport \"example.com/threadmcp/b\"\n\nfunc X() int { return b.B() }\n",
		"b/b.go":      "package b\n\nfunc B() int { return 1 }\n",
	})

	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	defer sess.Close()

	out := callJSON(t, sess, "analyze_dependencies", map[string]any{})

	graph, _ := out["dependency_graph"].(map[string]any)

	imports, _ := graph["PackageImports"].(map[string]any)
	for d, v := range imports {
		if !strings.HasSuffix(d, "/a") {
			continue
		}

		l, _ := v.([]any)
		if len(l) != 1 || l[0] != "example.com/threadmcp/b" {
			t.Errorf("PackageImports[a] = %v, want the tagx-only import", v)
		}

		return
	}

	t.Errorf("PackageImports = %v, want an entry for a", imports)
}

func TestAnalyzeDependencies_MermaidDrawsDirectWorkspaceImportsOfEveryConfig(t *testing.T) {
	dir := writeInlineWorkspace(t, map[string]string{
		"a/a.go":         "package a\n\nimport \"fmt\"\n\nfunc A() { fmt.Println() }\n",
		"a/a_windows.go": "package a\n\nimport \"example.com/threadmcp/b\"\n\nfunc W() int { return b.B() }\n",
		"b/b.go":         "package b\n\nimport \"example.com/threadmcp/c\"\n\nfunc B() int { return c.C() }\n",
		"c/c.go":         "package c\n\nfunc C() int { return 1 }\n",
		"d/d.go":         "package d\n",
		"d/d_test.go":    "package d\n\nimport \"example.com/threadmcp/a\"\n\nvar _ = a.A\n",
	})

	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	defer sess.Close()

	res := callTool(t, sess, "analyze_dependencies", map[string]any{"format": "mermaid"})

	want := "graph TD\n" +
		"  n0[\"a\"]\n" +
		"  n1[\"b\"]\n" +
		"  n2[\"c\"]\n" +
		"  n3[\"d\"]\n" +
		"  n0 --> n1\n" +
		"  n1 --> n2\n"
	if res.IsError || errText(res) != want {
		t.Errorf("result = %q (IsError %v), want %q", errText(res), res.IsError, want)
	}
}

func TestAnalyzeDependencies_MermaidRefusesSectionsItCannotDraw(t *testing.T) {
	dir := mbdWorkspace(t, nil)

	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	defer sess.Close()

	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"format": "dot"}, `unknown format "dot"`},
		{map[string]any{"format": "mermaid", "suggest_moves": true}, "draws only the package graph"},
		{map[string]any{"format": "mermaid", "detect_backwards": true}, "draws only the package graph"},
	} {
		res := callTool(t, sess, "analyze_dependencies", c.args)
		if !res.IsError || !strings.Contains(errText(res), c.want) {
			t.Errorf("%v: got %q (IsError %v), want an error containing %q", c.args, errText(res), res.IsError, c.want)
		}
	}
}
