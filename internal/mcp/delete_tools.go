package mcp

import (
	"context"
	"fmt"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/types"
)

// --- safe_delete ---

type SafeDeleteInput struct {
	Symbol     string `json:"symbol" jsonschema:"name of the symbol to delete"`
	SourceFile string `json:"source_file" jsonschema:"file containing the symbol declaration (refused when it does not declare the symbol)"`
	Force      bool   `json:"force,omitempty" jsonschema:"delete even if references exist (surviving call sites are reported in skipped_sites, not rewritten)"`
	Propagate  bool   `json:"propagate,omitempty" jsonschema:"for a method: also delete the interface methods it satisfies and the implementations of those (refused when one satisfies an interface outside the workspace or is a standard method such as String)"`
	DryRun     bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

// maxListedRefs bounds how many blocking references are spelled out in the
// elicitation dialog, so a symbol with hundreds of call sites still renders
// a small, readable prompt.
const maxListedRefs = 10

// safeDeleteConfirmInput keys the confirmation dialog in a tool call's input
// requests and responses.
const safeDeleteConfirmInput = "confirm_delete"

// safeDeleteConfirmMessage builds the message shown to the human user when a
// safe_delete would break one or more live references and force/dry_run
// were not set, so we need to ask before deleting.
func safeDeleteConfirmMessage(symbol string, refs []types.Blocker) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Deleting %q will break %d reference", symbol, len(refs))

	if len(refs) != 1 {
		b.WriteByte('s')
	}

	b.WriteString(":\n")

	n := min(len(refs), maxListedRefs)
	for _, ref := range refs[:n] {
		fmt.Fprintf(&b, "  %s:%d%s\n", ref.File, ref.Line, ref.Note())
	}

	if len(refs) > maxListedRefs {
		fmt.Fprintf(&b, "  …and %d more\n", len(refs)-maxListedRefs)
	}

	b.WriteString("\nDelete anyway?")

	return b.String()
}

// safeDeleteRequest resolves in against the loaded workspace. The caller holds
// the read lock.
func safeDeleteRequest(state *MCPServer, in SafeDeleteInput) (types.SafeDeleteRequest, error) {
	ws, err := state.GetWorkspace()
	if err != nil {
		return types.SafeDeleteRequest{}, err
	}

	return types.SafeDeleteRequest{Symbol: in.Symbol, SourceFile: resolveFile(ws, in.SourceFile), Force: in.Force, Propagate: in.Propagate}, nil
}

// safeDeleteBlockers returns what blocks deleting in's symbol under any build
// configuration.
func safeDeleteBlockers(state *MCPServer, in SafeDeleteInput) ([]types.Blocker, error) {
	state.RLock()
	defer state.RUnlock()

	req, err := safeDeleteRequest(state, in)
	if err != nil {
		return nil, fmt.Errorf("safe delete blockers: %w", err)
	}

	return state.GetEngine().SafeDeleteBlockingReferences(req)
}

// planSafeDelete plans in under every build configuration. The read lock stays
// held until the merged plan exists: a watcher batch takes the write lock and
// may drop a view being planned in.
func planSafeDelete(state *MCPServer, in SafeDeleteInput) (*types.RefactoringPlan, error) {
	state.RLock()
	defer state.RUnlock()

	req, err := safeDeleteRequest(state, in)
	if err != nil {
		return nil, fmt.Errorf("plan safe delete: %w", err)
	}

	return state.GetEngine().SafeDeleteAcrossConfigs(req)
}

// confirmSafeDelete decides whether an unforced, applying delete may go past
// its blockers. It reports whether the delete is to be forced, or returns the
// dialog to ask the user first; a client that cannot be asked gets the
// unforced delete and its refusal.
func confirmSafeDelete(req *mcpsdk.CallToolRequest, state *MCPServer, in SafeDeleteInput) (bool, *mcpsdk.ElicitParams, error) {
	if in.Force || in.DryRun {
		return in.Force, nil, nil
	}

	refs, err := safeDeleteBlockers(state, in)
	if err != nil || len(refs) == 0 {
		return false, nil, err
	}

	if !canConfirm(req.Session) {
		return false, nil, nil
	}

	answer, answered := req.Params.InputResponses[safeDeleteConfirmInput]
	if !answered {
		return false, confirmRequest(safeDeleteConfirmMessage(in.Symbol, refs)), nil
	}

	if !confirmAccepted(answer) {
		return false, nil, fmt.Errorf("deletion of %q cancelled: user did not confirm removing %d blocking reference(s)", in.Symbol, len(refs))
	}

	return true, nil, nil
}

func registerDeleteTools(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "safe_delete",
		Description: "Safely delete a symbol (function, type, variable, constant, method, struct field). If references exist, the human user is asked to confirm; the deletion is refused unless they accept or force is true. Surviving call sites are reported in skipped_sites, not rewritten. " +
			"References are looked for under every build configuration (GOOS/GOARCH variants, custom build tags) that covers the workspace, a declaration of the symbol in each configuration is deleted, and a mention in a file no configuration type-checks, or one the type checker could not resolve in a file with a type error, counts as a reference. " +
			"So does code that may give a constant's defined type an equal value at run time, by a non-constant conversion or by decoding. " +
			"For a method deleted without its type, so does a conversion of the type to an interface that has the method, in tests too, or, outside tests, to any or an interface from outside the workspace when some known interface has a method of that name. So does a go:embed directive for the file that declares an exported symbol. " +
			"`Type.Method` of a workspace interface deletes the method from the interface, with its doc and trailing comment; its implementations stay unless propagate is set, which deletes the interface method together with the methods that implement it (and, from an implementation, the interface methods it satisfies and their other implementations). A call of any of them outside the deleted code blocks, and so does a type assertion or type switch case naming the interface, whose meaning changes when it loses the method, as does a pointer to the interface given to errors.As or reflection, or the interface as a type argument of a generic function that asserts to it; code in any workspace package that depends on the interface, tests included, that stops type-checking without naming the method (a value converted to another interface that still has it, a type embedding the interface) refuses with the type errors, which force lists in skipped_sites. A refusal names each reference as file:line. A conversion to the interface whose method is deleted no longer needs the implementation. " +
			"A struct field that is only set by key in composite literals goes together with those keys, and with the variables and imports they leave unused. It is refused when the field is read or assigned anywhere, when a value makes a call or a channel receive, or when the struct is compared, used as a map key, or may be read by reflection (converted to an empty interface or given to generic code outside tests).",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in SafeDeleteInput) (*mcpsdk.CallToolResult, any, error) {
		force, dialog, err := confirmSafeDelete(req, state, in)
		if err != nil {
			return errResult(err), nil, nil
		}

		if dialog != nil {
			return &mcpsdk.CallToolResult{InputRequests: mcpsdk.InputRequestMap{safeDeleteConfirmInput: dialog}}, nil, nil
		}

		in.Force = force

		plan, err := planSafeDelete(state, in)
		if err != nil {
			return errResult(err), nil, nil
		}

		result, err := executePlan(state, plan, "safe delete "+in.Symbol, in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})
}
