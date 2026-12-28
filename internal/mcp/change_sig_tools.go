package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

// --- change_signature ---

type ParamSpec struct {
	Name string `json:"name" jsonschema:"parameter name"`
	Type string `json:"type" jsonschema:"parameter Go type"`
}

type ChangeSignatureInput struct {
	FunctionName string      `json:"function_name" jsonschema:"function or method name (use Type.Method for methods; a bare name that several methods of the file have is refused)"`
	SourceFile   string      `json:"source_file" jsonschema:"file containing the function"`
	Subcommand   string      `json:"subcommand" jsonschema:"operation: add_param, remove_param, add_return, remove_return, deref_param, move_param, group_params, narrow_param, or narrow_return"`
	Params       []ParamSpec `json:"params,omitempty" jsonschema:"full new parameter list (for add_param/remove_param/deref_param/group_params/narrow_param)"`
	Returns      []string    `json:"returns,omitempty" jsonschema:"full new return type list (for add_return/remove_return/narrow_return)"`
	DefaultValue string      `json:"default_value,omitempty" jsonschema:"default value for new parameter at call sites"`
	Position     int         `json:"position,omitempty" jsonschema:"position index of the new parameter (for add_param)"`
	Propagate    bool        `json:"propagate,omitempty" jsonschema:"propagate changes to interface declarations and sibling implementations"`
	DryRun       bool        `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

func registerChangeSignatureTools(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "change_signature",
		Description: `Change a function or method signature. Supports nine subcommands:
- add_param: add a new parameter (provide params list with the new param included, plus default_value and position)
- remove_param: remove a parameter (provide params list without the removed param). The argument for that parameter is dropped at every call. When a body uses the parameter and every call passes the same constant or nil, the constant takes its place in the body, joined with a string literal next to it on the line; nil does so where it is passed on, returned or stored and means the same (not a nil pointer as an interface); where a use needs a variable (it is assigned, or is in arithmetic) or the constant alone has another type, the parameter becomes a variable declared with it at the top of the body. Refused, listing every site and leaving files unchanged: identical unnamed parameters (ambiguous), a body that uses the parameter when the calls pass anything else or it cannot name the constant (also in implementations of an interface method), a reference that is not a call (a func value), a call that cannot be lined up with the parameters (f(g()) with a multi-value g, a method expression), a dropped argument that contains a call or a channel receive (type conversions are fine), and, for a variadic parameter, a call passing any variadic argument or xs.... A trailing variadic that no call fills can therefore be removed this way. An import that only the removed parameter's type or a dropped argument used is removed too, in every file the change edits; dot and blank imports are never removed. A local variable that only dropped arguments used goes too: 'x := load()' becomes 'load()', 'x, err := f()' becomes '_, err := f()', and a value without a call is deleted; remove_return does the same.
- add_return: add a new return value (provide returns list with the new type included). Return statements of the target get the zero value, 'x := f()' becomes 'x, _ := f()' and a discarded 'f()' becomes '_, _ = f()'; go and defer statements are left alone.
- remove_return: remove a return value (provide returns list without the removed type; empty to remove the only one; of neighbouring results with the same type the last goes). The result is dropped from 'x, err := f()' and from the target's return statements.
For add_return and remove_return the target, and with propagate its interface methods and implementations, are rewritten by object identity: a same-named function or method elsewhere is left alone. The change is refused, listing every site and leaving files unchanged, for: a call inside 'return f()', an argument or another expression or declaration, a use as a func value, a 'return g()' that forwards a multi-value call or a bare return of named results in the target, a returned value being dropped that contains a call or a receive, and, for remove_return, a variable holding the removed result that is read later. A removed error result is the exception: when the variable is bound by this call and never assigned again, its nil checks in if conditions ('err != nil', 'err == nil', alone or inside || and &&) are folded as if it were nil, so 'if err != nil { return err }' goes, 'else' and 'err == nil' branches stay, and an init statement keeps its call. A label that only the dropped branch used is refused; any other read, such as errors.Is(err, X), is refused. A variable declared inside a loop, switch or select body folds also when the same body assigns it again later, as each pass has its own; one from the loop header or from outside the body does not. A function W that forwards the call whole, 'return f()' with as many results as f, is refused for remove_return unless propagate is set; with propagate W loses the same result, and so do the methods that must change with it and the functions that forward W, and their callers are rewritten like f's. 'return f()' stays for two or more results and becomes 'f()' (then 'return' where it is not last) for one. A removed error is never dropped silently: every other return of such a W must give nil there, under every build configuration. A named result being removed must not be used in the body, except where the change deletes the use (its value in a return, the variable of a call that loses it) or where a ':=' among the body's own statements, before any other use, gives the name its type and so declares it from then on ('x, err := h()', 'v, ok := m[k]'); a use inside a func literal, and one that takes the variable's address (&err, a pointer-receiver method), is still refused, and so is a ':=' that is itself a call losing the result, and any ':=' that would declare the name with a type other than the result's (an untyped constant, a shift, 'min' of typed values, a comma-ok or receive on a named bool) or whose right side has an unknown type, in the place of the declaring one. An error that a variable of interface type holds, where the removed result is a concrete type and so never nil, is not folded but refused, and so is a W that returns it as an interface. 'return x, f()', 'return g(f())', a return inside a func literal, a generic W, a test entry point and a W used as a func value are refused.
- deref_param: change one parameter from *T to T (provide the full params list with that parameter's type as T). Every use in the body must be a plain read *p, which becomes p; any other use refuses the change. Nil checks are folded: 'p == nil || *p == nil' and 'p == nil || len(*p) == 0' (slice/map T, and the && mirrors) become value checks and accept literal nil arguments; a lone 'p == nil' folds to false/true and needs every call site to pass &x, otherwise (or if the fold is not a removable if) the whole change is refused. Call sites pass x for &x and *e for any other argument; references that are not calls, and calls that cannot be rewritten, are listed in skipped_sites. Not supported for interface methods or with propagate.
- move_param: put the parameters in another order (provide the full params list in the new order; every parameter needs a name or type of its own), and the arguments of every call with them. Refused, leaving files unchanged: an interface method or a method that satisfies one, a func value or method expression, f(g()) with a multi-value g, a variadic that would not stay last, a comment among the parameters or arguments, and a call where an argument with a call or receive would swap places with one that is not a constant.
- group_params: move two or more parameters into a new struct. Provide the new parameter list: the parameters that stay, in their order, and one new parameter whose type is the name of the struct to declare, e.g. [{ctx context.Context}, {v Version}]. The struct is declared above the function with one field per moved parameter (exported when the struct is), uses in the body read the fields, and every call passes a keyed literal. A parameter the body redeclares with := becomes a variable at the top of the body. Refused, leaving files unchanged: an interface method or a method that satisfies one (propagate is not supported), a func value or method expression, f(g()) with a multi-value g, a call whose arguments contain calls or receives that would run in another order, a comment among the parameters or arguments, a variadic, unnamed or blank parameter in the struct, a name that is taken, and an unexported struct when another package calls the function. One function per struct: an existing struct cannot be reused.
- narrow_param, narrow_return: change the type of one parameter or result from an interface to a concrete type that implements it (provide the full params or returns list with that one type changed). Type assertions to the new type on values that now have it are dropped, also where a variable carries the value: 'x.(*T)' becomes 'x' and 'v, ok := x.(*T)' becomes 'v, ok := x, true'. Every package that imports the function's package, directly or not, is type-checked with the new signature, and the change is refused, listing every site and leaving files unchanged, where it would add a type error (a func value of the old type, a type switch, an assertion to another type, an argument or returned value of another type) or turn a nil interface into a nil pointer: a nil argument or returned nil, a named result the body uses, a variable assigned nil, and a comparison with nil, except of a value straight from a function that only returns &x. Not supported for methods that satisfy an interface, or with propagate.
Generic functions and methods on generic types are refused.
Interfaces and implementations are found by go/types, so a same-named method with another signature is left alone. A method that satisfies an interface is refused unless propagate is set, which also changes the interface and every implementation (pointer receivers and types declared under other build configurations included). A method that satisfies an interface declared outside the workspace (io.Writer, http.Handler) is always refused, because the type would silently stop satisfying it; that check sees interfaces the workspace imports or mentions. A standard method, one whose name and signature go vet's stdmethods checks (MarshalJSON() ([]byte, error), Format(fmt.State, rune), ...) or is Error() string or String() string, is refused by every subcommand, because the interface it satisfies relies on that signature; a same-named method with another signature is allowed. find_implementations lists what a change would touch.
Every subcommand is type-checked before it is applied: the plan is applied in memory and the packages it edits are checked, and errors it would introduce refuse it, listed in the error (with dry_run: success false, the errors as blocking_issue and the diffs). Errors in files the plan reports as left unedited are not counted. Except for narrow_param and narrow_return only the packages the plan edits are checked, under the default build configuration of each view; a check that cannot run is listed in skipped_sites.
All call sites are updated automatically, under every build configuration (GOOS/GOARCH variants, custom build tags) that covers the workspace; a declaration with the same name in several configurations gets the same change, and an abort names the configuration it came from.`,
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in ChangeSignatureInput) (*mcpsdk.CallToolResult, any, error) {
		// The read lock stays held until the merged plan exists: a watcher
		// batch takes the write lock and may drop a view being planned in.
		unlock := state.readLock()
		defer unlock()

		plan, err := planChangeSignature(state, in)

		unlock()

		if err != nil {
			return errResult(err), nil, nil
		}

		result, err := executePlan(state, plan, fmt.Sprintf("change signature: %s %s", in.Subcommand, in.FunctionName), in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})
}

// planChangeSignature plans in under every build configuration. The caller
// holds the read lock.
func planChangeSignature(state *MCPServer, in ChangeSignatureInput) (*types.RefactoringPlan, error) {
	ws, err := state.GetWorkspace()
	if err != nil {
		return nil, fmt.Errorf("plan change signature: %w", err)
	}

	newParams := make([]refactor.Parameter, len(in.Params))
	for i, p := range in.Params {
		newParams[i] = refactor.Parameter{Name: p.Name, Type: p.Type}
	}

	return state.GetEngine().ChangeSignatureAcrossConfigs(refactor.ChangeSignatureRequest{
		FunctionName:         in.FunctionName,
		SourceFile:           resolveFile(ws, in.SourceFile),
		NewParams:            newParams,
		NewReturns:           in.Returns,
		Scope:                types.WorkspaceScope,
		PropagateToInterface: in.Propagate,
		DefaultValue:         in.DefaultValue,
		NewParamPosition:     in.Position,
		Subcommand:           in.Subcommand,
	})
}
