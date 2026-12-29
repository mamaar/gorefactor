package mcp

import (
	"context"
	"fmt"
	"runtime/debug"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/types"
)

// --- move_symbol ---

type MoveSymbolInput struct {
	Symbol      string   `json:"symbol,omitempty" jsonschema:"name of the one symbol to move; give exactly one of symbol and symbols"`
	Symbols     []string `json:"symbols,omitempty" jsonschema:"names of several symbols of from_package to move together; give exactly one of symbol and symbols"`
	FromPackage string   `json:"from_package" jsonschema:"source package path (relative to workspace root)"`
	ToPackage   string   `json:"to_package" jsonschema:"target package path (relative to workspace root)"`
	ToFile      string   `json:"to_file,omitempty" jsonschema:"file of to_package to put the symbols in, relative to the workspace root; created when missing, may be a _test.go file (a method is refused there when its type satisfies an interface through it), and allows to_package to equal from_package"`
	DryRun      bool     `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

// request is the move the input asks for, or an error when it names no symbol
// or both symbol and symbols.
func (in MoveSymbolInput) request(ws *types.Workspace) (types.MoveSymbolRequest, error) {
	if (in.Symbol == "") == (len(in.Symbols) == 0) {
		return types.MoveSymbolRequest{}, fmt.Errorf("give exactly one of symbol and symbols")
	}

	from := types.ResolvePackagePath(ws, in.FromPackage)

	req := types.MoveSymbolRequest{
		SymbolName:  in.Symbol,
		FromPackage: from,
		ToPackage:   types.ResolvePackagePath(ws, in.ToPackage),
		ToFile:      in.ToFile,
	}
	for _, name := range in.Symbols {
		req.Symbols = append(req.Symbols, types.QualifiedSymbol{Package: from, Name: name})
	}

	return req, nil
}

// label names the symbols the input moves.
func (in MoveSymbolInput) label() string {
	if in.Symbol != "" {
		return in.Symbol
	}

	return strings.Join(in.Symbols, ", ")
}

// --- move_package ---

type MovePackageInput struct {
	SourcePackage string `json:"source_package" jsonschema:"source package path"`
	TargetPackage string `json:"target_package" jsonschema:"target package path - absolute, relative to the workspace root, or a module import path; need not exist yet"`
	DryRun        bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

// --- move_dir ---

type MoveDirInput struct {
	SourceDir string `json:"source_dir" jsonschema:"source directory"`
	TargetDir string `json:"target_dir" jsonschema:"target directory"`
	DryRun    bool   `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

// --- move_packages ---

type PackageMappingInput struct {
	Source string `json:"source" jsonschema:"source package path"`
	Target string `json:"target" jsonschema:"target package path - absolute, relative to the workspace root, or a module import path; need not exist yet"`
}

type MovePackagesInput struct {
	Packages []PackageMappingInput `json:"packages" jsonschema:"list of source→target package mappings"`
	DryRun   bool                  `json:"dry_run,omitempty" jsonschema:"preview the changes without writing them - returns full before/after diffs for review; run again with dry_run=false to apply"`
}

// planMoveSymbol plans in and checks it under every build configuration. The
// read lock stays held until the plan exists: a watcher batch takes the write
// lock and may drop a view being checked.
func planMoveSymbol(state *MCPServer, in MoveSymbolInput) (*types.RefactoringPlan, error) {
	state.RLock()
	defer state.RUnlock()

	ws, err := state.GetWorkspace()
	if err != nil {
		return nil, err
	}

	req, err := in.request(ws)
	if err != nil {
		return nil, err
	}

	return state.GetEngine().MoveSymbolAcrossConfigs(req)
}

func registerMoveTools(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "move_symbol",
		Description: "Move a symbol (function, type, variable, constant) from one package to another. Updates all references across the workspace. " +
			"Give one name as symbol, or several as symbols to move them together. " +
			"Names declared together must be moved together through symbols: the constants of an iota group (or any group that repeats an expression implicitly) and the names of one declaration such as var a, b = f(). " +
			"Give to_file to choose the file of to_package that receives them (created when missing); it may be a _test.go file, in which case a symbol that a non-test file uses is refused, and it lets to_package equal from_package to move a symbol, or a method alone (Type.Method), between files of one package. " +
			"A source file the move leaves without declarations is deleted, unless it has a //go:build line or a package doc comment. " +
			"Moving a variable moves its initializer's side effects to the target package's init, and may change what it is initialized from. " +
			"A declaration moves out of a file with a build constraint only when nothing in the workspace is built elsewhere, to a file that does not have the constraint. " +
			"A move that would make a package import an internal one it cannot see is refused. " +
			"A move to another package is refused for a function or variable that a .s or .h file of its folder, or one elsewhere by its import path, uses or implements, as the program would no longer link. " +
			"A type does not take its constants along: name them in the same call, or the move is refused as an import cycle when its methods use constants left behind. " +
			"A type's methods move with it from every non-test file of its package; a method declared in a test file refuses the move, as does anything the move would have to edit in a generated file. " +
			"A method or struct field cannot be moved on its own: move its type. " +
			"The move is planned for the default build configuration and checked under every other one (GOOS/GOARCH variants, custom build tags) that covers the workspace; " +
			"it is refused when a file outside the default configuration references or declares the symbol.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in MoveSymbolInput) (result *mcpsdk.CallToolResult, _ any, retErr error) {
		defer func() {
			r := recover()
			if r == nil {
				return
			}

			stack := debug.Stack()
			state.logger.Error("panic in move_symbol handler",
				"symbol", in.label(),
				"from", in.FromPackage,
				"to", in.ToPackage,
				"panic", fmt.Sprintf("%v", r),
				"stack", string(stack),
			)
			result = errResult(fmt.Errorf("internal error (panic) in move_symbol: %v", r))
		}()

		plan, err := planMoveSymbol(state, in)
		if err != nil {
			return errResult(err), nil, nil
		}

		planResult, err := executePlan(state, plan, "move symbol "+in.label(), in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(planResult), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "move_package",
		Description: "Move an entire package to a new location. Non-Go files (embed assets, testdata, scripts) move with it, keeping their file mode, as does every file below it that no other package owns (a directory holding .go files outside testdata, or a go.mod, keeps its files). A symlink, a .git directory among them, or an existing target file is refused. Dry runs show each carried file as one summary line. Updates all import paths across the workspace. Moves and rewrites every .go file regardless of build constraints. Uses of the old package name are renamed with type information; a file that cannot be renamed safely keeps the old name as an import alias and is listed in skipped_sites. Aliased and dot imports are only re-pathed.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in MovePackageInput) (*mcpsdk.CallToolResult, any, error) {
		unlock := state.readLock()
		defer unlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}
		// Only the source is resolved here: ResolvePackagePath looks up packages
		// that already exist, which a move destination does not. The operation
		// resolves TargetPackage itself, as a path.
		src := types.ResolvePackagePath(ws, in.SourcePackage)

		plan, err := state.GetEngine().MovePackage(ws, types.MovePackageRequest{
			SourcePackage: src,
			TargetPackage: in.TargetPackage,
		})
		if err != nil {
			return errResult(err), nil, nil
		}

		unlock()

		result, err := executePlan(state, plan, "move package", in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "move_dir",
		Description: "Move a directory (and all packages inside it) to a new location. Every other file under it moves too, hidden files included, keeping its file mode. A symlink, a .git directory or a go.mod below it outside testdata, or an existing target file is refused. Dry runs show each carried file as one summary line. Moves and rewrites every .go file regardless of build constraints. Uses of the old package name are renamed with type information; a file that cannot be renamed safely keeps the old name as an import alias and is listed in skipped_sites. Aliased and dot imports are only re-pathed.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in MoveDirInput) (*mcpsdk.CallToolResult, any, error) {
		unlock := state.readLock()
		defer unlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		plan, err := state.GetEngine().MoveDir(ws, types.MoveDirRequest{
			SourceDir: in.SourceDir,
			TargetDir: in.TargetDir,
		})
		if err != nil {
			return errResult(err), nil, nil
		}

		unlock()

		result, err := executePlan(state, plan, "move directory", in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})

	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "move_packages",
		Description: "Move multiple packages atomically. All mappings are planned as one move, so packages that import each other and files that import several of them see every new path and name. A mapping that shares a source or target with another is refused, and so is a target that already holds Go files. Non-Go files (embed assets, testdata, scripts) move with each package, keeping their file mode, as does every file below it that no other package owns (a directory holding .go files outside testdata, or a go.mod, keeps its files). A symlink, a .git directory among them, or an existing target file is refused. Dry runs show each carried file as one summary line. Moves and rewrites every .go file regardless of build constraints. Uses of the old package name are renamed with type information; a file that cannot be renamed safely keeps the old name as an import alias and is listed in skipped_sites. Aliased and dot imports are only re-pathed.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in MovePackagesInput) (*mcpsdk.CallToolResult, any, error) {
		unlock := state.readLock()
		defer unlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		mappings := make([]types.PackageMapping, len(in.Packages))
		for i, m := range in.Packages {
			mappings[i] = types.PackageMapping{
				SourcePackage: types.ResolvePackagePath(ws, m.Source),
				// Destination left raw; see the move_package handler above.
				TargetPackage: m.Target,
			}
		}

		plan, err := state.GetEngine().MovePackages(ws, types.MovePackagesRequest{
			Packages: mappings,
		})
		if err != nil {
			return errResult(err), nil, nil
		}

		unlock()

		result, err := executePlan(state, plan, "move packages", in.DryRun)
		if err != nil {
			return errResult(err), nil, nil
		}

		return textResult(result), nil, nil
	})
}
