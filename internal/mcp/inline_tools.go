package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/types"
)

// --- inline_method ---

type InlineMethodInput struct {
	MethodName   string `json:"method_name" jsonschema:"name of the method to inline"`
	SourceStruct string `json:"source_struct" jsonschema:"name of the struct the method belongs to"`
	TargetFile   string `json:"target_file,omitempty" jsonschema:"file whose calls to inline; empty for every call in the workspace, test files included"`
	DryRun       bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

// --- inline_variable ---

type InlineVariableInput struct {
	VariableName string `json:"variable_name" jsonschema:"name of the variable to inline"`
	SourceFile   string `json:"source_file" jsonschema:"file containing the variable declaration"`
	Line         int    `json:"line,omitempty" jsonschema:"1-based line of the declaration, needed when the file declares several variables of that name"`
	DryRun       bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

// --- inline_function ---

type InlineFunctionInput struct {
	FunctionName string `json:"function_name" jsonschema:"name of the function to inline"`
	SourceFile   string `json:"source_file" jsonschema:"file containing the function definition"`
	DryRun       bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

// planInlineMethod plans in under every build configuration. The caller holds
// the read lock.
func planInlineMethod(state *MCPServer, in InlineMethodInput) (*types.RefactoringPlan, error) {
	ws, err := state.GetWorkspace()
	if err != nil {
		return nil, fmt.Errorf("plan inline method: %w", err)
	}

	tgt := in.TargetFile
	if tgt != "" {
		tgt = resolveFile(ws, tgt)
	}

	return state.GetEngine().InlineMethodAcrossConfigs(types.InlineMethodRequest{
		MethodName:   in.MethodName,
		SourceStruct: in.SourceStruct,
		TargetFile:   tgt,
	})
}

// planInlineFunction plans in under every build configuration. The caller
// holds the read lock.
func planInlineFunction(state *MCPServer, in InlineFunctionInput) (*types.RefactoringPlan, error) {
	ws, err := state.GetWorkspace()
	if err != nil {
		return nil, fmt.Errorf("plan inline function: %w", err)
	}

	return state.GetEngine().InlineFunctionAcrossConfigs(types.InlineFunctionRequest{
		FunctionName: in.FunctionName,
		SourceFile:   resolveFile(ws, in.SourceFile),
	})
}

func registerInlineTools(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "inline_method",
		Description: "Inline a method: replace its call sites, in target_file or without one in the whole workspace, with the method body; the method declaration is kept, and the receiver name in the body becomes the call's receiver expression. " +
			"The meaning is kept: an argument is written in place only where that gives the same, otherwise it is bound to a variable or the call becomes one of a function literal; a body that cannot act the same at a call is refused (an early return, defer, recover, a used variadic parameter, a name that means something else there). " +
			"A call inside another call of it is left with a warning: run again. A local variable or import that only the calls used is removed, keeping a call that gave the variable its value; skipped_sites lists one that cannot be. " +
			"When several packages declare a struct of that name, the calls in the target file, or in the workspace, decide which one is meant; calls to more than one are refused. " +
			"It is planned under every build configuration (GOOS/GOARCH variants, custom build tags), or every one that includes the target file; the inline is refused when those configurations declare the method with different bodies.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in InlineMethodInput) (*mcpsdk.CallToolResult, any, error) {
		// The read lock stays held until the merged plan exists: a watcher
		// batch takes the write lock and may drop a view being planned in.
		unlock := state.readLock()
		defer unlock()

		plan, err := planInlineMethod(state, in)

		unlock()

		if err != nil {
			return errResult(err), nil, nil
		}

		result, err := executePlan(state, plan, "inline method "+in.SourceStruct+"."+in.MethodName, in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "inline_variable",
		Description: "Inline a local variable: replace its uses with its value, parenthesized or converted where needed, and remove the declaration. " +
			"Refused when the result could differ: the variable is written again or has its address taken, a call or new slice, map or pointer is used more than once, " +
			"or a call, or a value other code may change, is used after the next statement or in another order. " +
			"The file must be part of the default build configuration.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in InlineVariableInput) (*mcpsdk.CallToolResult, any, error) {
		unlock := state.readLock()
		defer unlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		plan, err := state.GetEngine().InlineVariable(ws, types.InlineVariableRequest{
			VariableName: in.VariableName,
			SourceFile:   resolveFile(ws, in.SourceFile),
			Line:         in.Line,
		})
		if err != nil {
			return errResult(err), nil, nil
		}

		unlock()

		result, err := executePlan(state, plan, "inline variable "+in.VariableName, in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "inline_function",
		Description: "Inline a function: replace the calls from its own package with the function body; the function declaration is kept. " +
			"The meaning is kept: an argument is written in place only where that gives the same, otherwise it is bound to a variable or the call becomes one of a function literal; a body that cannot act the same at a call is refused (an early return, defer, recover, a used variadic parameter, a name that means something else there). " +
			"A call inside another call of it is left with a warning: run again. A local variable or import that only the calls used is removed, keeping a call that gave the variable its value; skipped_sites lists one that cannot be. " +
			"Call sites are rewritten under every build configuration (GOOS/GOARCH variants, custom build tags) that covers the workspace; the inline is refused when configurations declare the function with different bodies.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in InlineFunctionInput) (*mcpsdk.CallToolResult, any, error) {
		// The read lock stays held until the merged plan exists: a watcher
		// batch takes the write lock and may drop a view being planned in.
		unlock := state.readLock()
		defer unlock()

		plan, err := planInlineFunction(state, in)

		unlock()

		if err != nil {
			return errResult(err), nil, nil
		}

		result, err := executePlan(state, plan, "inline function "+in.FunctionName, in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})
}
