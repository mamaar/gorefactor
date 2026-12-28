package lsp

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mamaar/gorefactor/pkg/navigation"
)

// hintSettings is the part of the settings, by gopls's names, that says which
// hints to show. Hints is nil where they say nothing about it.
type hintSettings struct {
	Hints map[string]bool `json:"hints"`
}

type inlayHint struct {
	Position     position            `json:"position"`
	Label        string              `json:"label"`
	Kind         navigation.HintKind `json:"kind,omitempty"`
	PaddingLeft  bool                `json:"paddingLeft,omitempty"`
	PaddingRight bool                `json:"paddingRight,omitempty"`
	TextEdits    []textEdit          `json:"textEdits,omitempty"`
}

func (s *server) inlayHint(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p struct {
		documentParams

		Range span `json:"range"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	path, content, ok, err := goDocument(snap, p.TextDocument.URI)
	if err != nil || !ok {
		return []inlayHint{}, err
	}

	from, to, err := s.offsets(content, p.Range)
	if err != nil {
		return nil, err
	}

	found, err := snap.InlayHints(ctx, path, from, to, *s.hints.Load())
	if err != nil {
		return nil, fmt.Errorf("inlay hints: %w", err)
	}

	lines := s.encoding.index(content)
	out := make([]inlayHint, len(found))

	for i, h := range found {
		out[i] = inlayHint{Position: lines.position(h.Offset), Label: h.Label, Kind: h.Kind, PaddingLeft: h.PadLeft, PaddingRight: h.PadRight}

		for _, e := range h.Edits {
			out[i].TextEdits = append(out[i].TextEdits, textEdit{Range: lines.span(e.Offset, e.Offset), NewText: e.Text})
		}
	}

	return out, ctx.Err()
}

// offsets returns the ends of r in content, the end of the file for a place past it.
func (s *server) offsets(content []byte, r span) (from, to int, err error) {
	from, err = s.encoding.offset(content, r.Start)
	if err != nil {
		return 0, 0, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	to, err = s.encoding.offset(content, r.End)
	if err != nil {
		to = len(content)
	}

	return from, to, nil
}

// useHints shows the hints settings name from now on, or those of initialize
// where they name none.
func (s *server) useHints(settings *hintSettings) {
	hints := s.initialHints
	if settings != nil && settings.Hints != nil {
		hints = settings.Hints
	}

	s.hints.Store(&hints)
}

// configure asks the client for the settings, under the name it knows gopls's by.
func (s *server) configure() {
	wait := s.ask("workspace/configuration", map[string]any{"items": []map[string]any{{"section": "gopls"}}})

	s.background.Go(func() {
		var settings []*hintSettings

		err := wait(&settings)
		if err != nil {
			s.logger.Warn("no settings from the client", "err", err)
			return
		}

		if len(settings) == 0 {
			return
		}

		s.useHints(settings[0])

		if s.refreshesHints {
			err = s.ask("workspace/inlayHint/refresh", nil)(nil)
			if err != nil {
				s.logger.Debug("hints not refreshed", "err", err)
			}
		}
	})
}

// configurationChanged takes in new settings: asked for where the client can be
// asked, which sends what it means to, and else as they come.
func (s *server) configurationChanged(params json.RawMessage) error {
	if s.configurable {
		s.configure()
		return nil
	}

	var p struct {
		Settings *struct {
			hintSettings

			Gopls *hintSettings `json:"gopls"`
		} `json:"settings"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		return fmt.Errorf("params: %w", err)
	}

	switch {
	case p.Settings == nil:
		s.useHints(nil)
	case p.Settings.Gopls != nil:
		s.useHints(p.Settings.Gopls)
	default:
		s.useHints(&p.Settings.hintSettings)
	}

	return nil
}
