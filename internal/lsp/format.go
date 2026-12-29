package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/format"
	"go/parser"
	"go/token"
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
	Title       string         `json:"title"`
	Kind        string         `json:"kind"`
	Diagnostics []diagnostic   `json:"diagnostics,omitempty"`
	Edit        *workspaceEdit `json:"edit,omitempty"` // left out until resolved
	Data        *actionData    `json:"data,omitempty"`
	Command     *command       `json:"command,omitempty"`
	Disabled    *disabled      `json:"disabled,omitempty"`
}

// disabled says why an action that is listed cannot be run.
type disabled struct {
	Reason string `json:"reason"`
}

// formatting is gofmt. A file with a syntax error stays as it is, which the
// diagnostics explain.
func (s *server) formatting(_ context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	return s.formatted(snap, params, func(content []byte, formatted string, _ *span) []textEdit {
		return s.lineEdits(content, formatted)
	})
}

// rangeFormatting is those changes of gofmt that reach into the range.
func (s *server) rangeFormatting(_ context.Context, snap *navigation.Snapshot, params json.RawMessage) (any, error) {
	return s.formatted(snap, params, s.editsWithin)
}

// formatted answers a request to format the file named in params with what
// edits makes of gofmt's text.
func (s *server) formatted(
	snap *navigation.Snapshot, params json.RawMessage, edits func(content []byte, formatted string, within *span) []textEdit,
) (any, error) {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Range *span `json:"range"`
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

	return edits(content, ended(content, string(formatted)), p.Range), nil
}

// editsWithin returns the changes from content to formatted that reach into
// the lines of within, or none when these alone would not be formatted as the
// whole is: gofmt also moves lines, as those of imports.
func (s *server) editsWithin(content []byte, formatted string, within *span) []textEdit {
	if within == nil {
		return []textEdit{}
	}

	first, last := within.Start.Line, within.End.Line
	// A selection that ends before a line's first character leaves the line out.
	if within.End.Character == 0 && last > first {
		last--
	}

	from, to := strings.SplitAfter(string(content), "\n"), strings.SplitAfter(formatted, "\n")

	var chosen []hunk

	for _, h := range byLine(from, to, diffLines(from, to)) {
		if h.from <= last && max(h.fromEnd, h.from+1) > first {
			chosen = append(chosen, h)
		}
	}

	var after strings.Builder

	done := 0

	for _, h := range chosen {
		after.WriteString(strings.Join(from[done:h.from], ""))
		after.WriteString(strings.Join(to[h.to:h.toEnd], ""))
		done = h.fromEnd
	}

	after.WriteString(strings.Join(from[done:], ""))

	again, err := format.Source([]byte(after.String()))
	if err != nil || ended(content, string(again)) != formatted {
		return []textEdit{}
	}

	return s.hunkEdits(content, from, to, chosen)
}

// byLine splits the hunks that only change the space within lines into one
// for each line.
func byLine(from, to []string, hunks []hunk) []hunk {
	bare := func(line string) string { return strings.Join(strings.Fields(line), "") }

	var out []hunk

	for _, h := range hunks {
		n := h.fromEnd - h.from

		spacing := n == h.toEnd-h.to
		for i := 0; spacing && i < n; i++ {
			spacing = bare(from[h.from+i]) == bare(to[h.to+i])
		}

		if !spacing {
			out = append(out, h)
			continue
		}

		for i := range n {
			if from[h.from+i] != to[h.to+i] {
				out = append(out, hunk{h.from + i, h.from + i + 1, h.to + i, h.to + i + 1})
			}
		}
	}

	return out
}

// codeAction offers the fixes of analyzers, and to organize the imports when
// they are not.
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

	imports, err := s.importFixes(ctx, snap, path, content, p.Range, p.Context.Only)
	if err != nil {
		return nil, err
	}

	actions = append(actions, imports...)

	requires, err := s.requireActions(path, content, p.Range, p.Context.Only)
	if err != nil {
		return nil, err
	}

	actions = append(actions, requires...)

	if wanted(p.Context.Only, organizeImports) {
		after, err := organized(ctx, snap, path, content)
		if err != nil {
			return nil, err
		}

		edits := s.lineEdits(content, string(after))
		if len(edits) > 0 {
			edit := s.editOfFiles(map[string][]textEdit{path: edits}, s.diagnosis.versions())
			actions = append(actions, codeAction{Title: "Organize imports", Kind: organizeImports, Edit: &edit})
		}
	}

	refactors, err := s.refactorActions(ctx, snap, p.TextDocument.URI, path, content, p.Range, p.Context.Only)
	if err != nil {
		return nil, err
	}

	return append(actions, refactors...), nil
}

// organized returns content, the text of the file at path, with the imports it
// lacks added, those it does not use removed and the rest grouped. A file that
// gofmt left as it is stays formatted. One with a syntax error stays as it is.
func organized(ctx context.Context, snap *navigation.Snapshot, path string, content []byte) ([]byte, error) {
	fixed, err := snap.FixImports(ctx, path)
	if err != nil {
		return nil, err
	}

	return grouped(path, content, fixed)
}

// grouped returns fixed, the text content of the file at path with its imports
// changed, with them grouped, and formatted if content was.
func grouped(path string, content, fixed []byte) ([]byte, error) {
	module, siblings, err := modulesOf(path)
	if err != nil {
		return nil, err
	}

	after := fixed

	// A lone import has no group to be in.
	file, err := parser.ParseFile(token.NewFileSet(), path, fixed, parser.ImportsOnly)
	if err == nil && len(file.Imports) > 1 {
		after = []byte(refactor.OrganizeImports(string(fixed), module, siblings))
	}

	if bytes.Equal(after, content) {
		return content, nil
	}

	if !keptByGofmt(content) {
		return after, nil
	}

	after, err = format.Source(after)
	if err != nil {
		return nil, fmt.Errorf("organize imports: %w", err)
	}

	return after, nil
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

// ended is refactor.LineEnded of a string.
func ended(before []byte, after string) string { return string(refactor.LineEnded(before, []byte(after))) }

// keptByGofmt reports whether gofmt leaves content as it is, its line ends aside.
func keptByGofmt(content []byte) bool {
	out, err := format.Source(content)

	return err == nil && ended(content, string(out)) == string(content)
}

// lineEdits returns the edits that turn before into after, by whole lines that
// end as those of before do.
func (s *server) lineEdits(before []byte, after string) []textEdit {
	from, to := strings.SplitAfter(string(before), "\n"), strings.SplitAfter(ended(before, after), "\n")

	return s.hunkEdits(before, from, to, diffLines(from, to))
}

// hunkEdits returns hunks, of the lines from of before and the lines to, as edits.
func (s *server) hunkEdits(before []byte, from, to []string, hunks []hunk) []textEdit {
	place := func(line int) position {
		if line < len(from) {
			return position{Line: line}
		}

		return s.encoding.position(before, len(before))
	}

	edits := []textEdit{}
	for _, h := range hunks {
		edits = append(edits, textEdit{Range: span{Start: place(h.from), End: place(h.fromEnd)}, NewText: strings.Join(to[h.to:h.toEnd], "")})
	}

	return edits
}
