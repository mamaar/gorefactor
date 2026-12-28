package lsp

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mamaar/gorefactor/pkg/navigation"
)

// invoked is the protocol's trigger kind of a request the user made.
const invoked = 1

type parameterInformation struct {
	Label string `json:"label"`
}

type signatureInformation struct {
	Label           string                 `json:"label"`
	Documentation   *markupContent         `json:"documentation,omitempty"`
	Parameters      []parameterInformation `json:"parameters"`
	ActiveParameter *int                   `json:"activeParameter,omitempty"`
}

type signatureHelp struct {
	Signatures      []signatureInformation `json:"signatures"`
	ActiveSignature int                    `json:"activeSignature"`
	ActiveParameter *int                   `json:"activeParameter,omitempty"`
}

func (s *server) signatureHelp(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p struct {
		positionParams

		Help *struct {
			TriggerKind int  `json:"triggerKind"`
			IsRetrigger bool `json:"isRetrigger"`
		} `json:"context"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	path, content, ok, err := goDocument(snap, p.TextDocument.URI)
	if err != nil || !ok {
		return nil, err
	}

	offset, err := s.encoding.offset(content, p.Position)
	if err != nil {
		return nil, err
	}

	explicit := p.Help != nil && (p.Help.TriggerKind == invoked || p.Help.IsRetrigger)

	found, err := snap.SignatureHelp(ctx, path, offset, explicit)
	if err != nil {
		return nil, fmt.Errorf("signature help: %w", err)
	}

	if found == nil {
		return nil, ctx.Err()
	}

	info := signatureInformation{Label: found.Label, Parameters: make([]parameterInformation, len(found.Params))}
	for i, param := range found.Params {
		info.Parameters[i] = parameterInformation{Label: param}
	}

	if found.Active >= 0 {
		info.ActiveParameter = &found.Active
	}

	switch {
	case found.Doc == "":
	case s.signatureMarkdown:
		info.Documentation = &markupContent{Kind: "markdown", Value: navigation.DocMarkdown(found.Doc)}
	default:
		info.Documentation = &markupContent{Kind: "plaintext", Value: found.Doc}
	}

	return signatureHelp{Signatures: []signatureInformation{info}, ActiveParameter: info.ActiveParameter}, ctx.Err()
}
