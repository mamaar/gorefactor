package mcp

import (
	"context"
	"path/filepath"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/types"
)

// --- extract_method ---

type ExtractMethodInput struct {
	SourceFile    string `json:"source_file" jsonschema:"path to the source file (absolute or relative to workspace root)"`
	StartLine     int    `json:"start_line" jsonschema:"first line of the code block to extract"`
	EndLine       int    `json:"end_line" jsonschema:"last line of the code block to extract"`
	NewMethodName string `json:"new_method_name" jsonschema:"name for the new method"`
	TargetStruct  string `json:"target_struct" jsonschema:"name of the struct to attach the method to"`
	DryRun        bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

// --- extract_function ---

type ExtractFunctionInput struct {
	SourceFile      string `json:"source_file" jsonschema:"path to the source file"`
	StartLine       int    `json:"start_line" jsonschema:"first line of the code block to extract"`
	EndLine         int    `json:"end_line" jsonschema:"last line of the code block to extract"`
	NewFunctionName string `json:"new_function_name" jsonschema:"name for the new function"`
	DryRun          bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

// --- extract_interface ---

type ExtractInterfaceInput struct {
	SourceStruct  string   `json:"source_struct" jsonschema:"name of the struct to extract methods from"`
	InterfaceName string   `json:"interface_name" jsonschema:"name for the new interface"`
	Methods       []string `json:"methods" jsonschema:"list of method names to include in the interface"`
	Package       string   `json:"package,omitempty" jsonschema:"package that declares the struct; needed when several do"`
	TargetPackage string   `json:"target_package,omitempty" jsonschema:"package to place the new interface in, created when missing (empty for same package)"`
	DryRun        bool     `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

// --- extract_variable ---

type ExtractVariableInput struct {
	SourceFile   string `json:"source_file" jsonschema:"path to the source file"`
	StartLine    int    `json:"start_line" jsonschema:"line of the expression to extract"`
	EndLine      int    `json:"end_line" jsonschema:"end line of the expression"`
	VariableName string `json:"variable_name" jsonschema:"name for the new variable"`
	Expression   string `json:"expression" jsonschema:"the expression as written in the source; the first one on the lines is extracted"`
	DryRun       bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

// --- extract_constant ---

type ExtractConstantInput struct {
	SourceFile   string `json:"source_file" jsonschema:"path to the source file containing the literal"`
	Line         int    `json:"line" jsonschema:"1-based line of the literal"`
	Column       int    `json:"column" jsonschema:"1-based column of any position inside the literal"`
	ConstantName string `json:"constant_name" jsonschema:"name for the new package-level constant"`
	DryRun       bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

func resolveFile(ws *types.Workspace, path string) string {
	if filepath.IsAbs(path) {
		return path
	}

	return filepath.Join(ws.RootPath, path)
}

func registerExtractTools(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "extract_method",
		Description: "Extract a block of code into a new method on a struct. Parameters and return values are inferred automatically, with a context.Context first; `warnings` says so when there are many parameters. A block that returns early on some paths and falls through on others is accepted when the enclosing function or closure has no results (the new function returns a trailing bool, false when the block returned, and the call site returns on false) or when its last result is error and every early return is `return zero..., err` with a provably non-nil err; other mixes are refused.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in ExtractMethodInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()

		ws, err := state.GetWorkspace()
		if err != nil {
			state.RUnlock()
			return errResult(err), nil, nil
		}

		plan, err := state.GetEngine().ExtractMethod(ws, types.ExtractMethodRequest{
			SourceFile:    resolveFile(ws, in.SourceFile),
			StartLine:     in.StartLine,
			EndLine:       in.EndLine,
			NewMethodName: in.NewMethodName,
			TargetStruct:  in.TargetStruct,
		})
		if err != nil {
			state.RUnlock()
			return errResult(err), nil, nil
		}
		// executePlanWithUnlock releases the read lock, so no defer RUnlock needed
		result, err := executePlanWithUnlock(state, plan, "extract method "+in.NewMethodName, in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "extract_function",
		Description: "Extract a block of code into a new standalone function. Parameters and return values are inferred automatically, with a context.Context first; `warnings` says so when there are many parameters. A block that returns early on some paths and falls through on others is accepted when the enclosing function or closure has no results (the new function returns a trailing bool, false when the block returned, and the call site returns on false) or when its last result is error and every early return is `return zero..., err` with a provably non-nil err; other mixes are refused.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in ExtractFunctionInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()

		ws, err := state.GetWorkspace()
		if err != nil {
			state.RUnlock()
			return errResult(err), nil, nil
		}

		plan, err := state.GetEngine().ExtractFunction(ws, types.ExtractFunctionRequest{
			SourceFile:      resolveFile(ws, in.SourceFile),
			StartLine:       in.StartLine,
			EndLine:         in.EndLine,
			NewFunctionName: in.NewFunctionName,
		})
		if err != nil {
			state.RUnlock()
			return errResult(err), nil, nil
		}

		result, err := executePlanWithUnlock(state, plan, "extract function "+in.NewFunctionName, in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "extract_interface",
		Description: "Extract an interface from a struct's method set, promoted methods included. The new interface contains the specified methods and goes into interfaces.go of the target package. Refused, with nothing written, when the struct is generic, the name is taken, the target package may not name a type in a signature or would get an import cycle, or an existing interfaces.go is not built under every configuration.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in ExtractInterfaceInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()

		ws, err := state.GetWorkspace()
		if err != nil {
			state.RUnlock()
			return errResult(err), nil, nil
		}

		plan, err := state.GetEngine().ExtractInterface(ws, types.ExtractInterfaceRequest{
			SourceStruct:  in.SourceStruct,
			InterfaceName: in.InterfaceName,
			Methods:       in.Methods,
			SourcePackage: in.Package,
			TargetPackage: in.TargetPackage,
		})
		if err != nil {
			state.RUnlock()
			return errResult(err), nil, nil
		}

		result, err := executePlanWithUnlock(state, plan, "extract interface "+in.InterfaceName, in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "extract_variable",
		Description: "Extract an expression into a named variable, declared just before the statement that holds the expression. Only that occurrence is replaced. Refused when evaluating it there could give something else: in a loop condition, an else if or the right side of && or || unless its operands never change, or after a call in the same statement.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in ExtractVariableInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()

		ws, err := state.GetWorkspace()
		if err != nil {
			state.RUnlock()
			return errResult(err), nil, nil
		}

		plan, err := state.GetEngine().ExtractVariable(ws, types.ExtractVariableRequest{
			SourceFile:   in.SourceFile,
			StartLine:    in.StartLine,
			EndLine:      in.EndLine,
			VariableName: in.VariableName,
			Expression:   in.Expression,
		})
		if err != nil {
			state.RUnlock()
			return errResult(err), nil, nil
		}

		result, err := executePlanWithUnlock(state, plan, "extract variable "+in.VariableName, in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "extract_constant",
		Description: "Extract a literal (int, float, imaginary, char or string) into an untyped package-level constant and replace every equal literal in the package with it, test files included. Import paths and struct tags are never touched; occurrences where the name is shadowed or that sit in generated files are left alone and reported in skipped_sites.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in ExtractConstantInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()

		ws, err := state.GetWorkspace()
		if err != nil {
			state.RUnlock()
			return errResult(err), nil, nil
		}

		plan, err := state.GetEngine().ExtractConstant(ws, types.ExtractConstantRequest{
			SourceFile:   resolveFile(ws, in.SourceFile),
			Line:         in.Line,
			Column:       in.Column,
			ConstantName: in.ConstantName,
		})
		if err != nil {
			state.RUnlock()
			return errResult(err), nil, nil
		}

		result, err := executePlanWithUnlock(state, plan, "extract constant "+in.ConstantName, in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})
}
