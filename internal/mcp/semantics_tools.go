package mcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/semantics"
	"github.com/mamaar/gorefactor/pkg/types"
)

// SemanticOptions choose the code a semantic query sees.
type SemanticOptions struct {
	BuildConfig  string `json:"build_config,omitempty" jsonschema:"name of the build configuration to analyse, as load_workspace lists them (default: the first one that declares what is asked about)"`
	IncludeTests bool   `json:"include_tests,omitempty" jsonschema:"analyse test files too, as callers and as subjects (default false)"`
}

type CallGraphInput struct {
	Symbol    string   `json:"symbol" jsonschema:"function name, Type.Method, or an id a semantic tool returned"`
	Package   string   `json:"package,omitempty" jsonschema:"package path declaring it (empty for workspace-wide search)"`
	Direction string   `json:"direction" jsonschema:"callers or callees"`
	Depth     int      `json:"depth,omitempty" jsonschema:"how many calls to follow (default 1)"`
	Scope     []string `json:"scope,omitempty" jsonschema:"import paths whose functions are followed further, path/... for all below (default: all)"`
	Limit     int      `json:"limit,omitempty" jsonschema:"most calls to return (default 200)"`
	SemanticOptions
}

type FunctionSummaryInput struct {
	Symbol  string `json:"symbol" jsonschema:"function name, Type.Method, or an id a semantic tool returned, closures included"`
	Package string `json:"package,omitempty" jsonschema:"package path declaring it (empty for workspace-wide search)"`
	SemanticOptions
}

type ValueFlowInput struct {
	Symbol    string `json:"symbol" jsonschema:"function name, Type.Method, or an id a semantic tool returned"`
	Package   string `json:"package,omitempty" jsonschema:"package path declaring it (empty for workspace-wide search)"`
	Value     string `json:"value" jsonschema:"receiver, parameter[i], result[i] or the name of a parameter or captured variable, with the fields to go through, such as receiver.db or parameter[0].Items[*]"`
	Direction string `json:"direction,omitempty" jsonschema:"forward, where the value goes (default), or backward, where it comes from"`
	Depth     int    `json:"depth,omitempty" jsonschema:"how many calls to cross in a row (default 3)"`
	Limit     int    `json:"limit,omitempty" jsonschema:"most steps to return (default 100)"`
	SemanticOptions
}

type StructTypeInput struct {
	Type    string `json:"type" jsonschema:"name of a struct type"`
	Package string `json:"package,omitempty" jsonschema:"package path declaring it (empty for workspace-wide search)"`
	Field   string `json:"field,omitempty" jsonschema:"only this field of the type"`
	SemanticOptions
}

type SemanticScopeInput struct {
	Scope []string `json:"scope,omitempty" jsonschema:"import paths of the functions to look at, path/... for all below (default: the workspace)"`
	Limit int      `json:"limit,omitempty" jsonschema:"most entries of each list to return (default 50)"`
	SemanticOptions
}

// SemanticOutput is the answer to a semantic query.
type SemanticOutput struct {
	// BuildConfig is the configuration analysed, when there are several.
	BuildConfig string `json:"build_config,omitempty"`
	Result      any    `json:"result"`
	// UnanalyzedPackages lists the packages whose code could not be analysed.
	// Calls inside them are missing, and calls into them have unknown effects.
	UnanalyzedPackages []UnanalyzedPackage `json:"unanalyzed_packages,omitempty"`
}

type UnanalyzedPackage struct {
	Package string `json:"package"`
	Reason  string `json:"reason"`
}

const semanticNote = " Static analysis: `proven` holds whenever the code at the position runs, `potential` is one of several possibilities, and neither says that the code does run. " +
	"Code outside the workspace is not analysed."

func registerSemantics(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "call_graph",
		Description: "Follow the calls from or to a function `depth` levels deep, with every place they are written. Unlike call_hierarchy it resolves interface calls, function values, closures and callbacks to the functions they may run, and treats each closure as a function (`F$1`). " +
			"Each site has its `mode` (call, defer, go), `kind`, and `resolution`: exact for the one possible callee, potential with the `basis` it is known from, and `open` when others may run too. Calls without a known callee are in `unresolved`." + semanticNote,
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in CallGraphInput) (*mcpsdk.CallToolResult, any, error) {
		return semanticQuery(ctx, state, in.SemanticOptions, in.Package, func(p *semantics.Program, pkg string) (any, error) {
			return p.CallGraph(ctx, semantics.CallGraphQuery{
				Symbol: in.Symbol, Package: pkg, Direction: semantics.Direction(in.Direction), Depth: cmp.Or(in.Depth, 1), Scope: in.Scope, Limit: cmp.Or(in.Limit, 200),
			})
		}), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "function_summary",
		Description: "Summarise what a function does, everything it calls included: `effects` (fields, globals, maps, slices and pointers read and written, channel operations) with the chain of calls to each, where its results come from, the values it lets escape, what it captures and allocates, and how far its calls reach. " +
			"Objects are named by where the function gets them, such as `parameter[0].Items[*].Price`, `receiver.db` or a global variable; `[*]` is any element and `...` any fields that follow. Objects it makes and keeps to itself are left out. " +
			"What is given to code whose effects are not known is in `unknown`." + semanticNote,
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in FunctionSummaryInput) (*mcpsdk.CallToolResult, any, error) {
		return semanticQuery(ctx, state, in.SemanticOptions, in.Package, func(p *semantics.Program, pkg string) (any, error) {
			return p.Summary(ctx, in.Symbol, pkg)
		}), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "value_flow",
		Description: "Follow a parameter, result or field `forward` to where it goes or `backward` to where it comes from: through assignments, fields, pointers, interface conversions, closures, arguments and returns, across functions and packages. " +
			"Each step names the step it follows in `from`. The value itself is followed, not what is computed from it; `unknown_code` marks where it leaves the analysed code." + semanticNote,
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in ValueFlowInput) (*mcpsdk.CallToolResult, any, error) {
		return semanticQuery(ctx, state, in.SemanticOptions, in.Package, func(p *semantics.Program, pkg string) (any, error) {
			return p.ValueFlow(ctx, semantics.ValueFlowQuery{
				Symbol: in.Symbol, Package: pkg, Value: in.Value, Direction: cmp.Or(semantics.FlowDirection(in.Direction), semantics.Forward),
				Depth: cmp.Or(in.Depth, 3), Limit: cmp.Or(in.Limit, 100),
			})
		}), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "object_mutations",
		Description: "Find the places that change objects of a struct type, or what one of their fields leads to, writes through a pointer to a field or in a callee given the field included. " +
			"`fresh` marks objects the function has made itself, as when it initializes them. Taking an address does not count as a change." + semanticNote,
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in StructTypeInput) (*mcpsdk.CallToolResult, any, error) {
		return semanticQuery(ctx, state, in.SemanticOptions, in.Package, func(p *semantics.Program, pkg string) (any, error) {
			return p.ObjectMutations(ctx, semantics.FieldQuery{Type: in.Type, Package: pkg, Field: in.Field})
		}), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "field_usage",
		Description: "List the fields of a struct type with how many functions read and write each, and for every function that is given one, as a parameter or receiver, the fields it uses, its callees included. It shows how much of a broad dependency object each function needs. " +
			"`unknown` marks functions that hand the object to code not analysed, which may use any field." + semanticNote,
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in StructTypeInput) (*mcpsdk.CallToolResult, any, error) {
		return semanticQuery(ctx, state, in.SemanticOptions, in.Package, func(p *semantics.Program, pkg string) (any, error) {
			return p.FieldUsage(ctx, semantics.FieldQuery{Type: in.Type, Package: pkg, Field: in.Field})
		}), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "shared_state",
		Description: "Find state that is shared and changed: `globals` written after initialization with every access, `goroutines` with the objects a goroutine and the function that starts it may use at the same time, and `held` with the objects stored in several fields and changed through one of them. " +
			"Locks and other synchronization are not taken into account." + semanticNote,
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in SemanticScopeInput) (*mcpsdk.CallToolResult, any, error) {
		return semanticQuery(ctx, state, in.SemanticOptions, "", func(p *semantics.Program, _ string) (any, error) {
			return p.SharedState(ctx, semantics.SharedQuery{Scope: in.Scope, Limit: cmp.Or(in.Limit, 50)})
		}), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "call_structure",
		Description: "Measure the call graph: for each function how many it calls, reaches and is called by and how deep its calls go, those that reach most first; the groups of functions that recurse; the calls between packages; and the shortest chains by which a package calls another that calls it back." + semanticNote,
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in SemanticScopeInput) (*mcpsdk.CallToolResult, any, error) {
		return semanticQuery(ctx, state, in.SemanticOptions, "", func(p *semantics.Program, _ string) (any, error) {
			return p.CallStructure(ctx, semantics.StructureQuery{Scope: in.Scope, Limit: cmp.Or(in.Limit, 50)})
		}), nil, nil
	})
}

// semanticQuery runs query on the program of the first build configuration that
// has what it asks for. The import path given to query is that of pkg.
func semanticQuery(
	ctx context.Context, state *MCPServer, opts SemanticOptions, pkg string, query func(p *semantics.Program, pkg string) (any, error),
) *mcpsdk.CallToolResult {
	state.RLock()
	defer state.RUnlock()

	_, err := state.GetWorkspace()
	if err != nil {
		return errResult(err)
	}

	var (
		out     *SemanticOutput
		missing error // why the first configuration has no answer
		configs []string
	)

	err = state.GetEngine().InViews(func(v *analysis.View) (bool, error) {
		configs = append(configs, v.Config.String())
		if opts.BuildConfig != "" && v.Config.String() != opts.BuildConfig {
			return false, nil
		}

		path := ""

		if pkg != "" {
			found := v.Workspace.Packages[types.ResolvePackagePath(v.Workspace, pkg)]
			if found == nil {
				missing = cmp.Or(missing, fmt.Errorf("no package %q in the workspace", pkg))
				return false, nil
			}

			path = found.ImportPath
		}

		p, err := semantics.Load(ctx, v, opts.IncludeTests)
		if err != nil {
			return false, err
		}

		result, err := query(p, path)

		var refactorErr *types.RefactorError
		if errors.As(err, &refactorErr) && refactorErr.Type == types.SymbolNotFound {
			missing = cmp.Or(missing, err)
			return false, nil
		}

		if err != nil {
			return false, err
		}

		out = &SemanticOutput{BuildConfig: v.Config.String(), Result: result}
		for _, b := range p.Bodiless() {
			out.UnanalyzedPackages = append(out.UnanalyzedPackages, UnanalyzedPackage{Package: b.Package, Reason: b.Reason})
		}

		return true, nil
	})

	switch {
	case err != nil:
		return errResult(err)
	case out == nil && missing == nil:
		return errResult(fmt.Errorf("no build configuration %q, only: %s", opts.BuildConfig, strings.Join(configs, ", ")))
	case out == nil:
		return errResult(missing)
	}

	if len(state.Covering().Configs) == 1 {
		out.BuildConfig = ""
	}

	return textResult(out)
}
