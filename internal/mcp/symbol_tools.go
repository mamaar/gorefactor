package mcp

import (
	"context"
	"go/token"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/navigation"
)

type AnalyzeSymbolInput struct {
	Symbol  string `json:"symbol" jsonschema:"symbol name to analyze"`
	Package string `json:"package,omitempty" jsonschema:"package path to search in (empty for workspace-wide search)"`
}

type FindImplementationsInput struct {
	Package string `json:"package,omitempty" jsonschema:"package path of the type (empty to search the workspace)"`
	Type    string `json:"type" jsonschema:"name of the interface or concrete type"`
	Method  string `json:"method,omitempty" jsonschema:"report the matching methods instead of the types"`
}

type ImplementationInfo struct {
	Name            string   `json:"name"`
	Package         string   `json:"package"`
	File            string   `json:"file,omitempty"`
	Line            int      `json:"line,omitempty"`
	Column          int      `json:"column,omitempty"`
	PointerReceiver bool     `json:"pointer_receiver,omitempty"`
	External        bool     `json:"external,omitempty"`
	Configs         []string `json:"configs,omitempty"`
}

type SymbolInfo struct {
	Name      string          `json:"name"`
	Kind      string          `json:"kind"`
	Package   string          `json:"package"`
	File      string          `json:"file"`
	Line      int             `json:"line"`
	Column    int             `json:"column"`
	Exported  bool            `json:"exported"`
	Signature string          `json:"signature,omitempty"`
	Doc       string          `json:"doc,omitempty"`
	RefCount  int             `json:"reference_count"`
	Refs      []ReferenceInfo `json:"references,omitempty"`
	// UnverifiedRefs are places that name the symbol where a type error, such as
	// an import cycle, keeps them from being resolved.
	UnverifiedRefs []PossibleUseItem `json:"unverified_references,omitempty"`
	// Declarations is set when build configurations declare the symbol in
	// more than one place; File, Line and Column are the default configuration's, else the first that declares it.
	Declarations []DeclarationInfo `json:"declarations,omitempty"`
	// BuildConfigs is set when there is more than one build configuration.
	BuildConfigs []string `json:"build_configs,omitempty"`
	// UncoveredFiles are files next to the symbol or its references that no
	// configuration type-checks, so references in them are missing.
	UncoveredFiles []UncoveredFileInfo `json:"uncovered_files,omitempty"`
}

type DeclarationInfo struct {
	File    string   `json:"file"`
	Line    int      `json:"line"`
	Column  int      `json:"column"`
	Configs []string `json:"configs,omitempty"`
}

type ReferenceInfo struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

func registerAnalyzeSymbol(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "analyze_symbol",
		Description: "Analyze a symbol: find its definition, doc comment (`doc`), properties, and all references across the workspace under every build configuration, so declarations and callers in files excluded by build constraints are found. When configurations declare it in more than one place, `declarations` lists each with the configurations that declare it; `build_configs` and `uncovered_files` appear as for the planning tools. Only package-level symbols are addressable; function-local constants, types and variables are not. The name of methods of several types is refused: use Type.Method. Places that name the symbol but that a type error, such as an import cycle, leaves unresolved are listed in `unverified_references` and not counted.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in AnalyzeSymbolInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		report, err := state.GetEngine().AnalyzeSymbolAcrossConfigs(in.Symbol, in.Package)
		if err != nil {
			return errResult(err), nil, nil
		}

		symbol := report.Symbol

		// Any view reads the declaring file, also one its configuration leaves out.
		at := token.Position{Filename: symbol.File, Line: symbol.Line, Column: symbol.Column}
		declared, _ := navigation.DeclarationAt(state.GetEngine().WorkspaceSet().Primary(), at, symbol.Name)

		info := SymbolInfo{
			Name:      symbol.Name,
			Kind:      symbol.Kind.String(),
			Package:   symbol.Package,
			File:      symbol.File,
			Line:      symbol.Line,
			Column:    symbol.Column,
			Exported:  symbol.Exported,
			Signature: symbol.Signature,
			Doc:       declared.Doc,
			RefCount:  len(report.References),
		}
		if len(report.Declarations) > 1 {
			for _, d := range report.Declarations {
				info.Declarations = append(info.Declarations, DeclarationInfo{File: d.File, Line: d.Line, Column: d.Column, Configs: d.Configs})
			}
		}

		for _, ref := range report.References {
			info.Refs = append(info.Refs, ReferenceInfo{File: ref.File, Line: ref.Line, Column: ref.Column})
		}

		for _, use := range report.Unverified {
			info.UnverifiedRefs = append(info.UnverifiedRefs, PossibleUseItem{File: use.File, Line: use.Line, Reason: use.Unverified})
		}

		if len(report.Configs) > 1 {
			info.BuildConfigs = report.Configs
		}

		if len(report.Unchecked) > 0 {
			info.UncoveredFiles = uncheckedFileInfos(report.Unchecked, ws.RootPath)
		}

		return textResult(info), nil, nil
	})
}

func registerFindImplementations(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "find_implementations",
		Description: "For an interface, list the workspace types that implement it (`implementations`); for any other type, list the interfaces it satisfies (`interfaces`), from the workspace and from packages the workspace imports directly or whose interfaces its code mentions (`external`). " +
			"Matching is by go/types, so a same-named method with another signature does not count. `pointer_receiver` is set when only a pointer to the type satisfies the interface. " +
			"With `method`, file, line and column locate the matching methods instead of the types. " +
			"Runs under every build configuration; an entry reported by only some lists them in `configs`, and `build_configs` and `uncovered_files` appear as for the planning tools.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in FindImplementationsInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		report, err := state.GetEngine().FindImplementationsAcrossConfigs(in.Package, in.Type, in.Method)
		if err != nil {
			return errResult(err), nil, nil
		}

		items := make([]ImplementationInfo, len(report.Found))
		for i, f := range report.Found {
			items[i] = ImplementationInfo{
				Name: f.Name, Package: f.Package, File: f.File, Line: f.Line, Column: f.Column,
				PointerReceiver: f.PointerReceiver, External: f.External, Configs: f.Configs,
			}
		}

		key := "interfaces"
		if report.IsInterface {
			key = "implementations"
		}

		out := map[string]any{key: items, "count": len(items)}
		if len(report.Configs) > 1 {
			out["build_configs"] = report.Configs
		}

		if len(report.Unchecked) > 0 {
			out["uncovered_files"] = uncheckedFileInfos(report.Unchecked, ws.RootPath)
		}

		return textResult(out), nil, nil
	})
}
