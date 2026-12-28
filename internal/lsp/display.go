package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/mamaar/gorefactor/pkg/navigation"
)

type documentParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
}

// goDocument returns the path and text of the Go file asked about, and ok false
// for a document of another kind.
func goDocument(snap *navigation.Snapshot, uri string) (path string, content []byte, ok bool, err error) {
	path, err = pathOf(uri)
	if err != nil {
		return "", nil, false, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	if !strings.HasSuffix(path, ".go") {
		return path, nil, false, nil
	}

	content, err = snap.ReadFile(path)
	if err != nil {
		return "", nil, false, fmt.Errorf("read the file asked about: %w", err)
	}

	return path, content, true, nil
}

type documentHighlight struct {
	Range span                     `json:"range"`
	Kind  navigation.HighlightKind `json:"kind"`
}

func (s *server) documentHighlight(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p positionParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	path, content, ok, err := goDocument(snap, p.TextDocument.URI)
	if err != nil || !ok {
		return []documentHighlight{}, err
	}

	offset, err := s.encoding.offset(content, p.Position)
	if err != nil {
		return nil, err
	}

	found, err := snap.Highlights(ctx, path, offset)
	if err != nil {
		return nil, fmt.Errorf("highlights: %w", err)
	}

	lines := s.encoding.index(content)
	out := make([]documentHighlight, len(found))

	for i, h := range found {
		out[i] = documentHighlight{Range: lines.span(h.Offset, h.End), Kind: h.Kind}
	}

	return out, nil
}

type foldingRange struct {
	StartLine      int                 `json:"startLine"`
	StartCharacter int                 `json:"startCharacter"`
	EndLine        int                 `json:"endLine"`
	EndCharacter   int                 `json:"endCharacter"`
	Kind           navigation.FoldKind `json:"kind,omitempty"`
}

func (s *server) foldingRange(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p documentParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	path, content, ok, err := goDocument(snap, p.TextDocument.URI)
	if err != nil || !ok {
		return []foldingRange{}, err
	}

	found, err := snap.Folds(path, s.foldsLines)
	if err != nil {
		return nil, fmt.Errorf("folds: %w", err)
	}

	lines := s.encoding.index(content)
	out := make([]foldingRange, len(found))

	for i, f := range found {
		at := lines.span(f.Start, f.End)
		out[i] = foldingRange{
			StartLine: at.Start.Line, StartCharacter: at.Start.Character,
			EndLine: at.End.Line, EndCharacter: at.End.Character, Kind: f.Kind,
		}
	}

	return out, ctx.Err()
}

type selectionRange struct {
	Range  span            `json:"range"`
	Parent *selectionRange `json:"parent,omitempty"`
}

func (s *server) selectionRange(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p struct {
		documentParams

		Positions []position `json:"positions"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	path, content, ok, err := goDocument(snap, p.TextDocument.URI)
	if err != nil {
		return nil, err
	}

	if !ok {
		return nil, errors.New("selection ranges are of Go files")
	}

	offsets := make([]int, len(p.Positions))

	for i, at := range p.Positions {
		offsets[i], err = s.encoding.offset(content, at)
		if err != nil {
			return nil, err
		}
	}

	found, err := snap.Selections(path, offsets)
	if err != nil {
		return nil, fmt.Errorf("selections: %w", err)
	}

	lines := s.encoding.index(content)
	// One for each position, in their order.
	out := make([]selectionRange, len(found))

	for i, enclosing := range found {
		var parent *selectionRange

		for j := len(enclosing) - 1; j > 0; j-- {
			parent = &selectionRange{Range: lines.span(enclosing[j].Offset, enclosing[j].End), Parent: parent}
		}

		out[i] = selectionRange{Range: lines.span(enclosing[0].Offset, enclosing[0].End), Parent: parent}
	}

	return out, ctx.Err()
}

type documentLink struct {
	Range  span   `json:"range"`
	Target string `json:"target"`
}

func (s *server) documentLink(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p documentParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	path, content, ok, err := goDocument(snap, p.TextDocument.URI)
	if err != nil || !ok {
		return []documentLink{}, err
	}

	found, err := snap.Links(path)
	if err != nil {
		return nil, fmt.Errorf("links: %w", err)
	}

	lines := s.encoding.index(content)
	out := make([]documentLink, len(found))

	for i, l := range found {
		out[i] = documentLink{Range: lines.span(l.Offset, l.End), Target: l.Target}
	}

	return out, ctx.Err()
}
