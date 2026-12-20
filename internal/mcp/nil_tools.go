package mcp

import (
	"context"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/nilnil"
	"github.com/mamaar/gorefactor/pkg/analyzers/nilreceiver"
)

type DetectNilReceiverChecksInput struct {
	Package string `json:"package,omitempty" jsonschema:"specific package to analyze"`
}

type DetectNilNilReturnsInput struct {
	Package string `json:"package,omitempty" jsonschema:"specific package to analyze"`
}

func registerDetectNilReceiverChecks(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "detect_nil_receiver_checks",
		Description: "Detect methods that compare their own receiver to nil, anywhere in the body and including compound conditions. Generated files are skipped. first_statement marks checks in the condition of the method's first statement; receiver_type shows whether the receiver is a pointer or another nillable type such as a map.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DetectNilReceiverChecksInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		rr, err := analyzers.Run(ws, nilreceiver.Analyzer, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		results, _ := rr.Result.([]*nilreceiver.Result)

		return textResult(map[string]any{
			"violations":  results,
			"total_count": len(results),
		}), nil, nil
	})
}

func registerDetectNilNilReturns(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "detect_nil_nil_returns",
		Description: "Detect returns of nil for every result of a function whose last result is error, such as `return nil, nil`, which leave callers with neither a value nor an error; a sentinel error is usually clearer. Func literals are judged by their own signature (in_closure). result_types lists the non-error result types as written. A function whose non-error results are all slices or maps is not checked: their nil reads as an empty result. Bare returns of named results, `return f()`, generated files and lines with `//nolint:nilnil` are not checked.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DetectNilNilReturnsInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		state.GetEngine().EnsureTypeCheckedPackage(ws, in.Package)

		rr, err := analyzers.Run(ws, nilnil.Analyzer, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		results, _ := rr.Result.([]*nilnil.Result)

		return textResult(map[string]any{
			"violations":  results,
			"total_count": len(results),
		}), nil, nil
	})
}
