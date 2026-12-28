package mcp

import (
	"context"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/refactor"
)

type ImplementInterfaceInput struct {
	Type      string `json:"type" jsonschema:"name of the type that gets the methods"`
	Interface string `json:"interface" jsonschema:"the interface to implement, as the type's package would write it (Shape, io.Reader, Set[int]) or with its import path (example.com/m/shapes.Shape)"`
	Package   string `json:"package,omitempty" jsonschema:"package that declares the type; needed when several do"`
	Pointer   *bool  `json:"pointer_receiver,omitempty" jsonschema:"receiver for a type that has no methods yet; by default a pointer for a struct"`
	DryRun    bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

func registerGenerateTools(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "implement_interface",
		Description: "Declare the methods that a type lacks to implement an interface, with bodies that panic, after the type's methods. " +
			"The interface may be generic, embed others, or come from the standard library or a dependency; imports are added. " +
			"Refused when the type has a field or a method of another signature under one of the names, or the result would not compile.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in ImplementInterfaceInput) (*mcpsdk.CallToolResult, any, error) {
		unlock := state.readLock()
		defer unlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		plan, err := state.GetEngine().ImplementInterface(ws, refactor.ImplementInterfaceRequest{
			Type: in.Type, Package: in.Package, Interface: in.Interface, Pointer: in.Pointer,
		})
		if err != nil {
			return errResult(err), nil, nil
		}

		unlock()

		result, err := executePlan(state, plan, "implement "+in.Interface+" on "+in.Type, in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})
}
