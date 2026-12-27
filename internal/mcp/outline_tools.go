package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/navigation"
	"github.com/mamaar/gorefactor/pkg/types"
)

type PackageOutlineInput struct {
	Package string `json:"package" jsonschema:"package directory (absolute or relative to the workspace root), import path or unique name"`
}

type SearchSymbolsInput struct {
	Query string `json:"query" jsonschema:"letters of the name, in order; Type.Name for a field or method"`
}

type OutlineFile struct {
	File        string          `json:"file"`
	PackageName string          `json:"package_name"`
	Symbols     []OutlineSymbol `json:"symbols"`
}

type OutlineSymbol struct {
	Name     string                `json:"name"`
	Kind     navigation.SymbolKind `json:"kind"`
	Detail   string                `json:"detail,omitempty"`
	Line     int                   `json:"line"`
	Children []OutlineSymbol       `json:"children,omitempty"`
}

type FoundSymbolInfo struct {
	Name    string                `json:"name"`
	Kind    navigation.SymbolKind `json:"kind"`
	Package string                `json:"package"`
	File    string                `json:"file"`
	Line    int                   `json:"line"`
	Column  int                   `json:"column"`
}

type SearchSymbolsOutput struct {
	Symbols []FoundSymbolInfo `json:"symbols"`
	// Total counts every match; Truncated is set when Symbols holds fewer.
	Total     int  `json:"total"`
	Truncated bool `json:"truncated"`
}

func registerPackageOutline(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "package_outline",
		Description: "List what each .go file of a package declares, test files and files any build constraint leaves out included: types with their fields and methods of interfaces in `children`, functions, methods as `(Receiver).Name`, constants and variables, each with its line. Files that do not type-check or parse are listed as far as they can be read.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in PackageOutlineInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		ws, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		dir := types.ResolvePackagePath(ws, in.Package)
		// A package of files the default configuration leaves out is in none of ws's.
		if ws.Packages[dir] == nil {
			dir, err = types.ResolveNewPackagePath(ws, in.Package)
			if err != nil {
				return errResult(err), nil, nil
			}
		}

		view := state.set.Primary()

		files := navigation.PackageOutline(view, dir)
		if len(files) == 0 {
			return errResult(fmt.Errorf("no package %q in the workspace", in.Package)), nil, nil
		}

		out := make([]OutlineFile, len(files))
		for i, f := range files {
			out[i] = OutlineFile{File: f.Path, PackageName: f.Package, Symbols: outlineSymbols(f.Symbols)}
		}

		return textResult(map[string]any{"package": analysis.ComputeImportPath(ws, dir), "files": out}), nil, nil
	})
}

func outlineSymbols(symbols []navigation.Symbol) []OutlineSymbol {
	out := make([]OutlineSymbol, len(symbols))

	for i, s := range symbols {
		name := s.Name
		if s.Receiver != "" {
			name = "(" + s.Receiver + ")." + name
		}

		out[i] = OutlineSymbol{Name: name, Kind: s.Kind, Detail: s.Detail, Line: s.Line, Children: outlineSymbols(s.Children)}
	}

	return out
}

func registerSearchSymbols(s *mcpsdk.Server, state *MCPServer) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name: "search_symbols",
		Description: fmt.Sprintf("Find declarations in the workspace by part of their name: functions, methods, types, fields, constants and variables whose name holds the letters of `query` in order, whatever their case. Exact names come first, then prefixes, then word starts (`rs` for ReadStream), then the rest. A field or method is named `Type.Name` and matched by its own name unless `query` has a dot. At most %d are returned; `truncated` is set and `total` counts them all when there are more.",
			navigation.MaxFoundSymbols),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in SearchSymbolsInput) (*mcpsdk.CallToolResult, any, error) {
		state.RLock()
		defer state.RUnlock()

		_, err := state.GetWorkspace()
		if err != nil {
			return errResult(err), nil, nil
		}

		found, total, err := navigation.SearchSymbols(ctx, []*analysis.View{state.set.Primary()}, in.Query)
		if err != nil {
			return errResult(err), nil, nil
		}

		out := SearchSymbolsOutput{Symbols: make([]FoundSymbolInfo, len(found)), Total: total, Truncated: total > len(found)}
		for i, f := range found {
			out.Symbols[i] = FoundSymbolInfo{Name: f.Name, Kind: f.Kind, Package: f.Package, File: f.At.Path, Line: f.Line, Column: f.Column}
		}

		return textResult(out), nil, nil
	})
}
