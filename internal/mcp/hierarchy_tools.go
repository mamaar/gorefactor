package mcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/navigation"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

type CallHierarchyInput struct {
	Symbol    string `json:"symbol" jsonschema:"function name, or Type.Method (interface methods too)"`
	Package   string `json:"package,omitempty" jsonschema:"package path to search in (empty for workspace-wide search)"`
	Direction string `json:"direction" jsonschema:"incoming (who calls it) or outgoing (what it calls)"`
	Depth     int    `json:"depth,omitempty" jsonschema:"how many levels of calls to follow (default 1)"`
	File      string `json:"file,omitempty" jsonschema:"file that declares it, to tell functions of one name apart"`
	Line      int    `json:"line,omitempty" jsonschema:"line of its name in file, such as one of several init"`
}

type CallSiteInfo struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

type CallInfo struct {
	Name    string `json:"name"`
	Package string `json:"package,omitempty"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	// Column is left out for what is declared outside the workspace.
	Column int `json:"column,omitempty"`
	// Sites are where the calls are written, in the caller.
	Sites []CallSiteInfo `json:"sites,omitempty"`
	// Repeated is set for a function listed before, whose calls are there.
	Repeated bool        `json:"repeated,omitempty"`
	Calls    []*CallInfo `json:"calls,omitempty"`
}

type CallHierarchyOutput struct {
	// Symbol is each declaration asked about.
	Symbol []*CallInfo `json:"symbol,omitempty"`
	// Calls are those of all the declarations.
	Calls          []*CallInfo         `json:"calls"`
	BuildConfigs   []string            `json:"build_configs,omitempty"`
	UncoveredFiles []UncoveredFileInfo `json:"uncovered_files,omitempty"`
}

func registerCallHierarchy(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "call_hierarchy",
		Description: "List who calls a function or method (`direction` incoming) or what it calls (outgoing), following the calls `depth` levels deep, under every build configuration. " +
			"Calls inside closures belong to the enclosing declaration, and a package-level variable initializer that calls is listed as `init`. " +
			"Incoming calls of a method include those through an interface it satisfies, but those through an interface declared outside the workspace, such as io.Writer or error, count only in the method's own package; an outgoing call through an interface is one of the interface method. " +
			"Uses that are no calls, such as function values, are not listed. Callers in dependencies are not searched, and calls made by them are not followed. " +
			"A function listed before is marked `repeated` and not expanded again. " +
			"A `symbol` that names several functions is refused with their places: narrow it with `package`, Type.Method, or `file` and `line`.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in CallHierarchyInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		if in.File != "" {
			in.File = resolveFile(ws, in.File)
		}

		out, unchecked, err := callHierarchy(ctx, state.GetEngine(), ws.RootPath, in)
		if err != nil {
			return errResult(err), nil, nil
		}

		if len(unchecked) > 0 {
			out.UncoveredFiles = uncheckedFileInfos(unchecked, ws.RootPath)
		}

		return textResult(out), nil, nil
	})
}

// callNodeID identifies a function across build configurations.
type callNodeID struct {
	path           string
	line           int
	receiver, name string
}

func idOf(n navigation.CallNode) callNodeID {
	return callNodeID{n.At.Path, n.At.Line, n.Receiver, n.Name}
}

// callGraph is the calls found under every configuration.
type callGraph struct {
	nodes  map[callNodeID]navigation.CallNode
	goroot string
	// edges holds, per node, where the calls between it and each neighbor are written.
	edges    map[callNodeID]map[callNodeID]map[CallSiteInfo]bool
	external map[callNodeID]bool
}

func callHierarchy(
	ctx context.Context, engine *refactor.DefaultEngine, root string, in CallHierarchyInput,
) (*CallHierarchyOutput, []analysis.UncheckedFile, error) {
	if in.Direction != "incoming" && in.Direction != "outgoing" {
		return nil, nil, fmt.Errorf("direction must be incoming or outgoing, not %q", in.Direction)
	}

	if in.Depth < 0 {
		return nil, nil, errors.New("depth must be positive")
	}

	depth := max(in.Depth, 1)

	goroot, err := navigation.GoRoot(root)
	if err != nil {
		return nil, nil, err
	}

	graph := &callGraph{
		goroot:   goroot,
		nodes:    make(map[callNodeID]navigation.CallNode),
		edges:    make(map[callNodeID]map[callNodeID]map[CallSiteInfo]bool),
		external: make(map[callNodeID]bool),
	}
	roots := make(map[callNodeID]bool)

	configs, unchecked, err := engine.EachView(func(v *analysis.View) ([]string, error) {
		err := v.Parser.EnsureAllTypeCheckedContext(ctx, v.Workspace)
		if err != nil {
			return nil, err
		}

		dir := ""
		if in.Package != "" {
			dir = types.ResolvePackagePath(v.Workspace, in.Package)
		}

		var level []navigation.CallNode

		for _, node := range navigation.FunctionsNamed(v, dir, in.Symbol) {
			if in.File != "" && node.At.Path != in.File || in.Line != 0 && node.At.Line != in.Line {
				continue
			}

			level = append(level, node)
			roots[idOf(node)] = true
			graph.nodes[idOf(node)] = node
		}

		return graph.follow(ctx, v, level, in.Direction == "incoming", depth)
	})
	if err != nil {
		return nil, nil, err
	}

	if len(roots) == 0 {
		// The symbol lookup says whether there is no such name at all.
		_, err := engine.AnalyzeSymbolAcrossConfigs(in.Symbol, in.Package)
		if err != nil {
			return nil, nil, err
		}

		return nil, nil, fmt.Errorf("%s is not a function or method, or not declared at that file and line", in.Symbol)
	}

	found, err := graph.only(in.Symbol, slices.SortedFunc(maps.Keys(roots), compareCallNodes))
	if err != nil {
		return nil, nil, err
	}

	out := graph.tree(found, depth)
	if len(configs) > 1 {
		out.BuildConfigs = configs
	}

	return out, unchecked, nil
}

// only returns the declarations of the one function that name means among
// found, those of its build configurations, and refuses when there are several.
// A function takes precedence over methods of its name.
func (g *callGraph) only(name string, found []callNodeID) ([]callNodeID, error) {
	isFunction := func(id callNodeID) bool { return id.receiver == "" }
	if slices.ContainsFunc(found, isFunction) {
		found = slices.DeleteFunc(found, func(id callNodeID) bool { return !isFunction(id) })
	}

	type function struct {
		pkg, receiver string
		line          int // tells several init of a package apart
		file          string
	}

	functions := make(map[function]bool)
	packages := make(map[string]bool)

	var places, methods []string

	for _, id := range found {
		node := g.nodes[id]
		f := function{pkg: node.Package, receiver: node.Receiver}

		if node.Receiver == "" && node.Name == "init" {
			f.file, f.line = id.path, id.line
		}

		functions[f] = true
		packages[node.Package] = true

		spelled := g.info(id).Name
		methods = append(methods, spelled)
		places = append(places, fmt.Sprintf("%s.%s at %s:%d", node.Package, spelled, id.path, id.line))
	}

	switch {
	case len(functions) == 1:
		return found, nil
	case len(packages) == 1 && !strings.Contains(name, ".") && found[0].receiver != "":
		return nil, types.AmbiguousMethodError(name, slices.Compact(slices.Sorted(slices.Values(methods))))
	}

	return nil, fmt.Errorf("%s is ambiguous, pass package, Type.Method, or file and line: %s", name, strings.Join(places, ", "))
}

// follow adds the calls of level, as v has them, depth levels deep, and returns
// the directories of what it found in the workspace.
func (g *callGraph) follow(ctx context.Context, v *analysis.View, level []navigation.CallNode, incoming bool, depth int) ([]string, error) {
	var dirs []string

	seen := make(map[callNodeID]bool)
	for _, n := range level {
		seen[idOf(n)] = true
		dirs = append(dirs, filepath.Dir(n.At.Path))
	}

	for ; depth > 0 && len(level) > 0; depth-- {
		var next []navigation.CallNode

		for _, node := range level {
			var (
				calls []navigation.Call
				err   error
			)

			if incoming {
				calls, err = navigation.Callers(ctx, v, node.At.Location)
			} else {
				calls, err = navigation.Callees(v, node.At.Location, g.goroot)
			}

			if err != nil {
				return nil, err
			}

			for _, call := range calls {
				id := idOf(call.Node)
				g.add(idOf(node), call, incoming)

				_, inside := v.Workspace.ImportToPath[call.Node.Package]
				if !inside {
					g.external[id] = true
					continue
				}

				dirs = append(dirs, filepath.Dir(call.Node.At.Path))

				if !seen[id] {
					seen[id] = true

					next = append(next, call.Node)
				}
			}
		}

		level = next
	}

	return dirs, nil
}

func (g *callGraph) add(from callNodeID, call navigation.Call, incoming bool) {
	to := idOf(call.Node)
	g.nodes[to] = call.Node

	if g.edges[from] == nil {
		g.edges[from] = make(map[callNodeID]map[CallSiteInfo]bool)
	}

	if g.edges[from][to] == nil {
		g.edges[from][to] = make(map[CallSiteInfo]bool)
	}

	for _, s := range call.Sites {
		g.edges[from][to][CallSiteInfo{File: s.Path, Line: s.Line, Column: s.Column}] = true
	}
}

func compareCallNodes(a, b callNodeID) int {
	return cmp.Or(cmp.Compare(a.path, b.path), cmp.Compare(a.line, b.line), cmp.Compare(a.receiver, b.receiver), cmp.Compare(a.name, b.name))
}

// tree unfolds the graph from roots level by level, so that each function is
// expanded where it is closest to them.
func (g *callGraph) tree(roots []callNodeID, depth int) *CallHierarchyOutput {
	type pending struct {
		id    callNodeID
		calls *[]*CallInfo
	}

	out := &CallHierarchyOutput{Calls: []*CallInfo{}}
	seen := make(map[callNodeID]bool)

	var level []pending

	for _, id := range roots {
		seen[id] = true
		out.Symbol = append(out.Symbol, g.info(id))
		level = append(level, pending{id, &out.Calls})
	}

	for ; depth > 0 && len(level) > 0; depth-- {
		var next []pending

		for _, at := range level {
			for _, id := range slices.SortedFunc(maps.Keys(g.edges[at.id]), compareCallNodes) {
				info := g.info(id)
				info.Sites = slices.SortedFunc(maps.Keys(g.edges[at.id][id]), func(a, b CallSiteInfo) int {
					return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
				})
				*at.calls = append(*at.calls, info)

				if seen[id] {
					info.Repeated = true
					continue
				}

				seen[id] = true
				next = append(next, pending{id, &info.Calls})
			}
		}

		level = next
	}

	return out
}

func (g *callGraph) info(id callNodeID) *CallInfo {
	node := g.nodes[id]

	name := node.Name
	if node.Receiver != "" {
		name = node.Receiver + "." + name
	}

	info := &CallInfo{Name: name, Package: node.Package, File: node.At.Path, Line: node.At.Line, Column: node.At.Column}
	if g.external[id] {
		info.Column = 0
	}

	return info
}
