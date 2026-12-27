package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/mamaar/gorefactor/pkg/navigation"
)

type markupContent struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type hover struct {
	Contents markupContent `json:"contents"`
	Range    span          `json:"range"`
}

func (s *server) hover(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p positionParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	path, offset, err := s.place(snap, p.TextDocument.URI, p.Position)
	if err != nil {
		return nil, err
	}

	found, err := snap.Hover(ctx, path, offset)
	if errors.Is(err, navigation.ErrNoIdentifier) {
		return nil, nil //nolint:nilnil // null says there is nothing to show
	}

	if err != nil {
		return nil, err
	}

	at, err := s.locations(snap, []navigation.Location{found.At})
	if err != nil {
		return nil, err
	}

	contents := markupContent{Kind: "plaintext", Value: hoverText(found)}
	if s.markdown {
		contents = markupContent{Kind: "markdown", Value: hoverMarkdown(found)}
	}

	return hover{Contents: contents, Range: at[0].Range}, nil
}

// hoverMarkdown is the declaration, its doc comment and the link, apart.
func hoverMarkdown(h *navigation.Hover) string {
	// A fence ends at one as long as itself, which the code may hold in a comment or string.
	fence := "```"
	for strings.Contains(h.Code, fence) {
		fence += "`"
	}

	parts := []string{fence + "go\n" + strings.TrimRight(h.Code, "\n") + "\n" + fence}

	if h.Doc != "" {
		parts = append(parts, strings.TrimRight(navigation.DocMarkdown(h.Doc), "\n"))
	}

	if h.Link != "" {
		parts = append(parts, "[`"+h.LinkName+"` on pkg.go.dev]("+h.Link+")")
	}

	return strings.Join(parts, "\n\n---\n\n")
}

func hoverText(h *navigation.Hover) string {
	parts := []string{h.Code, h.Doc, h.Link}

	var out []string

	for _, part := range parts {
		if part != "" {
			out = append(out, strings.TrimRight(part, "\n"))
		}
	}

	return strings.Join(out, "\n\n")
}
