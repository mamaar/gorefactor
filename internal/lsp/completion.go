package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/mamaar/gorefactor/pkg/navigation"
)

// completionSupport is what the client takes in a completion.
type completionSupport struct {
	snippets      bool
	insertReplace bool // an edit with one range to insert at and one to replace
	markdown      bool // in documentation
}

const snippetFormat = 2

// completionKinds are the protocol's numbers.
var completionKinds = map[navigation.CompletionKind]int{
	navigation.MethodCompletion:    2,
	navigation.FunctionCompletion:  3,
	navigation.FieldCompletion:     5,
	navigation.VariableCompletion:  6,
	navigation.TypeCompletion:      7,
	navigation.InterfaceCompletion: 8,
	navigation.PackageCompletion:   9,
	navigation.LiteralCompletion:   12,
	navigation.KeywordCompletion:   14,
	navigation.PathCompletion:      17,
	navigation.ConstantCompletion:  21,
	navigation.StructCompletion:    22,
}

type insertReplaceEdit struct {
	NewText string `json:"newText"`
	Insert  span   `json:"insert"`
	Replace span   `json:"replace"`
}

type completionItem struct {
	Label               string               `json:"label"`
	Kind                int                  `json:"kind,omitempty"`
	Detail              string               `json:"detail,omitempty"`
	Documentation       *markupContent       `json:"documentation,omitempty"`
	SortText            string               `json:"sortText,omitempty"`
	FilterText          string               `json:"filterText,omitempty"`
	InsertTextFormat    int                  `json:"insertTextFormat,omitempty"`
	TextEdit            any                  `json:"textEdit,omitempty"` // a textEdit or an insertReplaceEdit
	AdditionalTextEdits []textEdit           `json:"additionalTextEdits,omitempty"`
	Data                *navigation.DocPlace `json:"data,omitempty"`
}

type completionList struct {
	IsIncomplete bool             `json:"isIncomplete"`
	Items        []completionItem `json:"items"`
}

func (s *server) completion(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p positionParams

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	path, offset, err := s.place(snap, p.TextDocument.URI, p.Position)
	if err != nil {
		return nil, fmt.Errorf("server completion: %w", err)
	}

	content, err := snap.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the file asked about: %w", err)
	}

	found, err := snap.Complete(ctx, path, offset)
	if errors.Is(err, context.Canceled) {
		return nil, err
	}

	if err != nil {
		return nil, fmt.Errorf("complete: %w", err)
	}

	return s.completionList(content, found), nil
}

func (s *server) completionList(content []byte, found *navigation.Completions) completionList {
	out := completionList{IsIncomplete: found.Incomplete, Items: make([]completionItem, len(found.Items))}
	// Most items share their places, and each is counted from the start of the file.
	places := make(map[int]position)
	at := func(offset int) position {
		p, ok := places[offset]
		if !ok {
			p = s.encoding.position(content, offset)
			places[offset] = p
		}

		return p
	}

	for i, c := range found.Items {
		item := completionItem{
			Label:      c.Label,
			Kind:       completionKinds[c.Kind],
			Detail:     c.Detail,
			SortText:   fmt.Sprintf("%05d", i),
			FilterText: c.Label,
			Data:       c.Declared,
		}

		text := c.Text
		if c.Snippet != "" && s.completions.snippets {
			text, item.InsertTextFormat = c.Snippet, snippetFormat
		}

		start := at(c.Start)

		if s.completions.insertReplace {
			item.TextEdit = insertReplaceEdit{NewText: text, Insert: span{start, at(found.Offset)}, Replace: span{start, at(found.End)}}
		} else {
			// The rest of the name goes only where it is the end of what is
			// written: it may be a word of its own.
			end := found.Offset

			rest := string(content[found.Offset:found.End])
			if rest != "" && strings.HasSuffix(c.Label, rest) {
				end = found.End
			}

			item.TextEdit = textEdit{Range: span{start, at(end)}, NewText: text}
		}

		if c.Import != nil {
			p := at(c.Import.Offset)
			item.AdditionalTextEdits = []textEdit{{Range: span{p, p}, NewText: ended(content, c.Import.Text)}}
		}

		out.Items[i] = item
	}

	return out
}

// resolveCompletion adds the documentation of an item, which is read only for
// the one looked at.
func (s *server) resolveCompletion(_ context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var item map[string]any

	var data struct {
		Data *navigation.DocPlace `json:"data"`
	}

	err := errors.Join(json.Unmarshal(params, &item), json.Unmarshal(params, &data))
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	if data.Data == nil {
		return item, nil
	}

	doc := snap.Documentation(*data.Data)

	switch {
	case doc == "":
	case s.completions.markdown:
		item["documentation"] = markupContent{Kind: "markdown", Value: navigation.DocMarkdown(doc)}
	default:
		item["documentation"] = markupContent{Kind: "plaintext", Value: doc}
	}

	return item, nil
}
