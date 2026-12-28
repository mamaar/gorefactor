package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/mamaar/gorefactor/pkg/navigation"
)

// tokenSupport is which of the kinds and modifiers of tokens the client knows.
type tokenSupport struct {
	kinds     []bool // by navigation.TokenKind
	modifiers uint32
}

func supportedTokens(kinds, modifiers []string) tokenSupport {
	out := tokenSupport{kinds: make([]bool, len(navigation.TokenKinds))}

	for i, name := range navigation.TokenKinds {
		out.kinds[i] = slices.Contains(kinds, name)
	}

	for i, name := range navigation.TokenModifiers {
		if slices.Contains(modifiers, name) {
			out.modifiers |= 1 << i
		}
	}

	return out
}

type semanticTokens struct {
	Data []int `json:"data"`
}

// semanticTokens answers for the range params name, or else the whole file.
func (s *server) semanticTokens(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p struct {
		documentParams

		Range *span `json:"range"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	out := semanticTokens{Data: []int{}} // the protocol has no null here

	path, content, ok, err := goDocument(snap, p.TextDocument.URI)
	if err != nil || !ok {
		return out, err
	}

	from, to := 0, len(content)

	if p.Range != nil {
		from, to, err = s.offsets(content, *p.Range)
		if err != nil {
			return nil, err
		}
	}

	found, err := snap.SemanticTokens(ctx, path, from, to)
	if err != nil {
		return nil, fmt.Errorf("semantic tokens: %w", err)
	}

	out.Data = s.encodeTokens(content, found)

	return out, ctx.Err()
}

// encodeTokens writes each token relative to the one before, as the protocol does.
func (s *server) encodeTokens(content []byte, tokens []navigation.Token) []int {
	lines := s.encoding.index(content)
	out := make([]int, 0, 5*len(tokens))

	var last position

	for _, t := range tokens {
		if !s.semanticSupport.kinds[t.Kind] {
			continue
		}

		at := lines.position(t.Offset)

		column := at.Character
		if at.Line == last.Line {
			column -= last.Character
		}

		out = append(out, at.Line-last.Line, column, lines.width(content[t.Offset:t.End]), int(t.Kind), int(t.Modifiers&s.semanticSupport.modifiers))
		last = at
	}

	return out
}
