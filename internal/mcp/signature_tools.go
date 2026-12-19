package mcp

import (
	"context"
	"path/filepath"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

type DetectVariadicsInput struct {
	Package string `json:"package,omitempty" jsonschema:"list only the declarations of this package; calls are still counted across the workspace"`
}

type VariadicItem struct {
	Function  string   `json:"function"`
	Signature string   `json:"signature"`
	File      string   `json:"file"`
	Line      int      `json:"line"`
	Column    int      `json:"column"`
	Configs   []string `json:"configs,omitempty"`
	CallSites int      `json:"call_sites"`
	ZeroArgs  int      `json:"zero_args"`
	OneArg    int      `json:"one_arg"`
	ManyArgs  int      `json:"many_args"`
	Spread    int      `json:"spread"`
	ValueUses int      `json:"value_uses"`
}

type DetectUnusedParamsInput struct {
	Package string `json:"package,omitempty" jsonschema:"list only the declarations of this package; calls are still counted across the workspace"`
}

type UnusedParamItem struct {
	Function  string   `json:"function"`
	Signature string   `json:"signature"`
	Param     string   `json:"param"`
	Index     int      `json:"index"`
	Blank     bool     `json:"blank,omitempty"`
	File      string   `json:"file"`
	Line      int      `json:"line"`
	Column    int      `json:"column"`
	Configs   []string `json:"configs,omitempty"`
	CallSites int      `json:"call_sites"`
	Fixable   bool     `json:"fixable"`
	Propagate bool     `json:"propagate,omitempty"`
	Reason    string   `json:"reason,omitempty"`
}

type DetectAlwaysNilErrorsInput struct {
	Package string `json:"package,omitempty" jsonschema:"list only the declarations of this package; calls are still counted across the workspace"`
}

type AlwaysNilErrorItem struct {
	Function  string   `json:"function"`
	Signature string   `json:"signature"`
	File      string   `json:"file"`
	Line      int      `json:"line"`
	Column    int      `json:"column"`
	Configs   []string `json:"configs,omitempty"`
	CallSites int      `json:"call_sites"`
	Fixable   bool     `json:"fixable"`
	Propagate bool     `json:"propagate,omitempty"`
	Reason    string   `json:"reason,omitempty"`
}

type TypeErrorItem struct {
	File  string `json:"file"`
	Error string `json:"error"`
}

func registerDetectVariadics(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "detect_variadics",
		Description: "Detect variadic functions, methods and methods of top-level named interfaces, and how the workspace calls each one, to find variadics added to avoid updating call sites: a parameter that every call leaves empty or fills with one value is a candidate for removal or a plain parameter; when zero_args equals call_sites and the body does not use it, change_signature remove_param removes it. " +
			"Each finding counts call_sites, split into zero_args, one_arg and many_args by the number of variadic arguments passed, and spread for calls passing a slice (xs...), plus value_uses for uses as a func value, whose calls cannot be counted. " +
			"Calls come from the whole workspace including test files and generated code, merged across build configurations; package limits only which declarations are listed. A call through an interface counts for the interface method and not for its implementations, which are listed separately. Calls from outside the workspace are not visible, so low counts on an exported function prove nothing about its external callers. " +
			"Declarations in generated files, func literals, named func types and anonymous or local interfaces are not listed. Files no configuration type-checks are listed in uncovered_files: calls in them are missing from the counts, and variadics they declare are missing from the list. Non-test files with a type error under some configuration are listed with their first error in type_error_files: calls inside an erroring expression may be missing from the counts. configs names the configurations declaring a finding, omitted when all do.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DetectVariadicsInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		request := refactor.VariadicsRequest{Packages: packageFilter(ws, in.Package)}

		report, err := state.GetEngine().VariadicsAcrossConfigs(request)
		if err != nil {
			return errResult(err), nil, nil
		}

		items := make([]VariadicItem, len(report.Findings))
		for i, f := range report.Findings {
			items[i] = VariadicItem{
				Function:  f.Function,
				Signature: f.Signature,
				File:      relativeTo(ws.RootPath, f.File),
				Line:      f.Line,
				Column:    f.Column,
				Configs:   f.Configs,
				CallSites: f.CallSites,
				ZeroArgs:  f.ZeroArgs,
				OneArg:    f.OneArg,
				ManyArgs:  f.ManyArgs,
				Spread:    f.Spread,
				ValueUses: f.ValueUses,
			}
		}

		out := map[string]any{
			"variadics":   items,
			"total_count": len(items),
		}
		addDetectHeader(out, ws, report.DetectHeader)

		return textResult(out), nil, nil
	})
}

func registerDetectUnusedParams(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "detect_unused_params",
		Description: "Detect function and method parameters that no body reads, to find dead parameters left by refactors. Each finding names the function, the parameter and its index, and its call_sites. Unnamed parameters and parameters named _ are listed with blank. " +
			"fixable says whether change_signature remove_param would accept removing it, using the same checks except that a constant every call passes is not followed into a body: it is false, with a reason, when the function is used as a func value, when a call passes an argument that contains a call or a channel receive, a multi-value call or a method expression, when removal is ambiguous (identical unnamed parameters), when the method satisfies an interface declared outside the workspace, or when it satisfies a workspace interface and an implementation reads the parameter. A method that satisfies workspace interfaces whose implementations all leave the parameter unused is fixable with propagate set: pass propagate to change_signature. " +
			"A parameter counts as unused when no body reads it under any build configuration; a variant of the function in another configuration that reads it makes the finding not fixable. Calls come from the whole workspace including test files, merged across build configurations; package limits only which declarations are listed. Calls from outside the workspace are not visible, so a parameter of an exported function can be unused here and still be passed by external callers, and removing it breaks them. " +
			"Interface methods, functions without a body, func literals and declarations in generated files are not listed. Files no configuration type-checks are listed in uncovered_files, and non-test files with a type error under some configuration in type_error_files: calls in them may be missing. configs names the configurations declaring a finding, omitted when all do.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DetectUnusedParamsInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		request := refactor.UnusedParamsRequest{Packages: packageFilter(ws, in.Package)}

		report, err := state.GetEngine().UnusedParamsAcrossConfigs(request)
		if err != nil {
			return errResult(err), nil, nil
		}

		items := make([]UnusedParamItem, len(report.Findings))
		for i, f := range report.Findings {
			items[i] = UnusedParamItem{
				Function:  f.Function,
				Signature: f.Signature,
				Param:     f.Param,
				Index:     f.Index,
				Blank:     f.Blank,
				File:      relativeTo(ws.RootPath, f.File),
				Line:      f.Line,
				Column:    f.Column,
				Configs:   f.Configs,
				CallSites: f.CallSites,
				Fixable:   f.Fixable,
				Propagate: f.Propagate,
				Reason:    strings.ReplaceAll(f.Reason, ws.RootPath+string(filepath.Separator), ""),
			}
		}

		out := map[string]any{
			"unused_params": items,
			"total_count":   len(items),
		}
		addDetectHeader(out, ws, report.DetectHeader)

		return textResult(out), nil, nil
	})
}

func registerDetectAlwaysNilErrors(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "detect_always_nil_errors",
		Description: "Detect functions and methods whose last result is error and whose every return returns nil, to find error results that are never set, left by refactors. Each finding names the function, its file and line, and its call_sites. " +
			"fixable says whether change_signature remove_return would accept removing the error result, using the same checks, planned under every build configuration, including the type check and the generated-file check on the finished plan: it is false, with a reason, when the function is used as a func value, when a call uses its results in an expression (a return value, argument or operand) or reads the error variable other than in a nil check that remove_return can fold, when a method satisfies an interface declared outside the workspace, when a method it satisfies in the workspace has an implementation that does not always return nil, or when it is a go test entry point or generic. A method that satisfies workspace interfaces whose implementations all return nil is fixable with propagate set: pass propagate to change_signature. So is a function whose call another function returns whole ('return f()'): that function loses the result too, if it gives nil at its other returns. " +
			"A return with no results, a bare return and a return forwarding another call's results do not count, so such a function is not listed, and a func literal's returns do not count toward its enclosing function. A function with no return statement is not listed. " +
			"A function with a named error result that its body mentions, closures included, is not listed. A function declared in several build configurations is listed only when every configuration declaring it always returns nil. Calls come from the whole workspace including test files, merged across build configurations; package limits only which declarations are listed. Calls from outside the workspace are not visible, so an exported function can return nil here and still be called by external code that reads its error. " +
			"Interface methods, functions without a body and declarations in generated files are not listed. Files no configuration type-checks are listed in uncovered_files, and non-test files with a type error under some configuration in type_error_files: calls in them may be missing. configs names the configurations declaring a finding, omitted when all do.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in DetectAlwaysNilErrorsInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		request := refactor.AlwaysNilErrorsRequest{Packages: packageFilter(ws, in.Package)}

		report, err := state.GetEngine().AlwaysNilErrorsAcrossConfigs(request)
		if err != nil {
			return errResult(err), nil, nil
		}

		items := make([]AlwaysNilErrorItem, len(report.Findings))
		for i, f := range report.Findings {
			items[i] = AlwaysNilErrorItem{
				Function:  f.Function,
				Signature: f.Signature,
				File:      relativeTo(ws.RootPath, f.File),
				Line:      f.Line,
				Column:    f.Column,
				Configs:   f.Configs,
				CallSites: f.CallSites,
				Fixable:   f.Fixable,
				Propagate: f.Propagate,
				Reason:    strings.ReplaceAll(f.Reason, ws.RootPath+string(filepath.Separator), ""),
			}
		}

		out := map[string]any{
			"always_nil_errors": items,
			"total_count":       len(items),
		}
		addDetectHeader(out, ws, report.DetectHeader)

		return textResult(out), nil, nil
	})
}

// packageFilter returns the names a declaration's package may go by when the
// caller limits a detector to pkg, or nil for no limit. The joined path covers
// a directory only another configuration holds a package in.
func packageFilter(ws *types.Workspace, pkg string) []string {
	if pkg == "" {
		return nil
	}

	return []string{pkg, types.ResolvePackagePath(ws, pkg), filepath.Join(ws.RootPath, pkg)}
}

// addDetectHeader adds what a declaration detector reports about the build
// configurations it ran under to out.
func addDetectHeader(out map[string]any, ws *types.Workspace, h refactor.DetectHeader) {
	if len(h.Configs) > 1 {
		out["build_configs"] = h.Configs
	}

	if len(h.Unchecked) > 0 {
		out["uncovered_files"] = uncheckedFileInfos(h.Unchecked, ws.RootPath)
	}

	if len(h.TypeErrors) == 0 {
		return
	}

	typeErrors := make([]TypeErrorItem, len(h.TypeErrors))
	for i, e := range h.TypeErrors {
		typeErrors[i] = TypeErrorItem{File: relativeTo(ws.RootPath, e.File.Path), Error: e.Err.Error()}
	}

	out["type_error_files"] = typeErrors
}
