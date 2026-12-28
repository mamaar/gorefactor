package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/navigation"
)

// symbolKinds are the protocol's numbers for them.
var symbolKinds = map[navigation.SymbolKind]int{
	navigation.TypeSymbol:      5, // Class
	navigation.MethodSymbol:    6,
	navigation.FieldSymbol:     8,
	navigation.InterfaceSymbol: 11,
	navigation.FunctionSymbol:  12,
	navigation.VariableSymbol:  13,
	navigation.ConstantSymbol:  14,
	navigation.StructSymbol:    23,
}

type documentSymbol struct {
	Name           string           `json:"name"`
	Detail         string           `json:"detail,omitempty"`
	Kind           int              `json:"kind"`
	Range          span             `json:"range"`
	SelectionRange span             `json:"selectionRange"`
	Children       []documentSymbol `json:"children,omitempty"`
}

type symbolInformation struct {
	Name          string   `json:"name"`
	Kind          int      `json:"kind"`
	Location      location `json:"location"`
	ContainerName string   `json:"containerName,omitempty"`
}

// documentSymbol outlines the text of one file, whether or not a package includes it.
func (s *server) documentSymbol(_ context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p positionParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	path, err := pathOf(p.TextDocument.URI)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	content, err := snap.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the file asked about: %w", err)
	}

	fset := token.NewFileSet()

	// A file with errors is outlined as far as it can be repaired.
	file, err := analysis.ParseRepaired(fset, path, content, parser.SkipObjectResolution)
	if file == nil {
		return nil, fmt.Errorf("parse: %w", err)
	}

	found := s.documentSymbols(content, navigation.Outline(fset, file))
	if s.nestedSymbols {
		return found, nil
	}

	return flattened(p.TextDocument.URI, "", found), nil
}

func (s *server) documentSymbols(content []byte, symbols []navigation.Symbol) []documentSymbol {
	out := make([]documentSymbol, len(symbols))

	for i, symbol := range symbols {
		name := symbol.Name
		if symbol.Receiver != "" {
			name = "(" + symbol.Receiver + ")." + name
		}

		out[i] = documentSymbol{
			Name:           name,
			Detail:         symbol.Detail,
			Kind:           symbolKinds[symbol.Kind],
			Range:          s.span(content, symbol.Whole),
			SelectionRange: s.span(content, symbol.At),
			Children:       s.documentSymbols(content, symbol.Children),
		}
	}

	return out
}

// flattened lists symbols for a client that cannot show them nested.
func flattened(uri, container string, symbols []documentSymbol) []symbolInformation {
	out := make([]symbolInformation, 0, len(symbols))

	for _, symbol := range symbols {
		out = append(out, symbolInformation{Name: symbol.Name, Kind: symbol.Kind, Location: location{URI: uri, Range: symbol.Range}, ContainerName: container})
		out = append(out, flattened(uri, symbol.Name, symbol.Children)...)
	}

	return out
}

func (s *server) workspaceSymbol(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p struct {
		Query string `json:"query"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	found, err := snap.Symbols(ctx, p.Query)
	if err != nil {
		return nil, err
	}

	at := make([]navigation.Location, len(found))
	for i, f := range found {
		at[i] = f.At
	}

	locations, err := s.locations(snap, at)
	if err != nil {
		return nil, err
	}

	out := make([]symbolInformation, len(found))
	for i, f := range found {
		out[i] = symbolInformation{Name: f.Name, Kind: symbolKinds[f.Kind], Location: locations[i], ContainerName: f.Package}
	}

	return out, nil
}
