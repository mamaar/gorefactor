package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/format"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/navigation"
	"github.com/mamaar/gorefactor/pkg/refactor"
)

const organizeImports = "source.organizeImports"

type textEdit struct {
	Range   span   `json:"range"`
	NewText string `json:"newText"`
}

type workspaceEdit struct {
	Changes         map[string][]textEdit `json:"changes,omitempty"`
	DocumentChanges []documentEdit        `json:"documentChanges,omitempty"`
}

type codeAction struct {
	Title       string        `json:"title"`
	Kind        string        `json:"kind"`
	Diagnostics []diagnostic  `json:"diagnostics,omitempty"`
	Edit        workspaceEdit `json:"edit"`
}

// formatting is gofmt. A file with a syntax error stays as it is, which the
// diagnostics explain.
func (s *server) formatting(_ context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	_, content, err := editable(snap, p.TextDocument.URI)
	if err != nil {
		return nil, err
	}

	formatted, err := format.Source(content)
	if err != nil {
		return []textEdit{}, nil //nolint:nilerr // see above
	}

	return s.lineEdits(content, string(formatted)), nil
}

// codeAction offers the fixes of analyzers, and to group and sort the imports
// when they are not.
func (s *server) codeAction(ctx context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Range   span `json:"range"`
		Context struct {
			Only []string `json:"only"`
		} `json:"context"`
	}

	err := json.Unmarshal(params, &p)
	if err != nil {
		return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	actions := []codeAction{}

	path, content, err := editable(snap, p.TextDocument.URI)
	if err != nil || content == nil {
		return actions, err
	}

	fixes, err := s.fixActions(ctx, snap, path, content, p.Range, p.Context.Only)
	if err != nil {
		return nil, err
	}

	actions = append(actions, fixes...)

	if !wanted(p.Context.Only, organizeImports) {
		return actions, nil
	}

	module, siblings, err := modulesOf(path)
	if err != nil || module == "" {
		return actions, err
	}

	edits := s.lineEdits(content, refactor.OrganizeImports(string(content), module, siblings))
	if len(edits) > 0 {
		edit := workspaceEdit{Changes: map[string][]textEdit{p.TextDocument.URI: edits}}
		actions = append(actions, codeAction{Title: "Organize imports", Kind: organizeImports, Edit: edit})
	}

	return actions, nil
}

// wanted reports whether kind is among the kinds asked for, or within one. No
// kinds stand for all.
func wanted(only []string, kind string) bool {
	for _, o := range only {
		if o == kind || strings.HasPrefix(kind, o+".") {
			return true
		}
	}

	return len(only) == 0
}

// editable returns the file at uri with its text, which is empty for a
// generated file as those are not to be edited.
func editable(snap *navigation.Snapshot, uri string) (path string, content []byte, err error) {
	path, err = pathOf(uri)
	if err != nil {
		return "", nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
	}

	content, err = snap.ReadFile(path)
	if err != nil {
		return "", nil, fmt.Errorf("read the file asked about: %w", err)
	}

	if refactor.IsGeneratedSource(path, content) {
		return path, nil, nil
	}

	return path, content, nil
}

// modulesOf returns the path of the module path is in, empty when there is
// none, and those of the modules in its go.work.
func modulesOf(path string) (module string, siblings []string, err error) {
	mod := analysis.GoModFile(filepath.Dir(path))
	if mod == "" {
		return "", nil, nil
	}

	content, err := os.ReadFile(mod)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil, nil
	}

	if err != nil {
		return "", nil, fmt.Errorf("read the module file: %w", err)
	}

	siblings, err = refactor.DiscoverWorkspaceModules(filepath.Dir(mod))

	return modfile.ModulePath(content), siblings, err
}

// lineEdits returns the edits that turn before into after, by whole lines.
func (s *server) lineEdits(before []byte, after string) []textEdit {
	from, to := strings.SplitAfter(string(before), "\n"), strings.SplitAfter(after, "\n")

	place := func(line int) position {
		if line < len(from) {
			return position{Line: line}
		}

		return s.encoding.position(before, len(before))
	}

	edits := []textEdit{}
	for _, h := range diffLines(from, to) {
		edits = append(edits, textEdit{Range: span{Start: place(h.from), End: place(h.fromEnd)}, NewText: strings.Join(to[h.to:h.toEnd], "")})
	}

	return edits
}
