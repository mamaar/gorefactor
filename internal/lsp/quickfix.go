package lsp

import (
	"bytes"
	"context"
	"go/format"
	"slices"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/navigation"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

const (
	quickFix     = "quickfix"
	sourceFixAll = "source.fixAll"

	// Each quick fix type-checks the package, so a large selection would take
	// seconds. Ceiling: fix all has the rest.
	maxQuickFixes = 50
)

// fixActions offers the fixes of the findings that reach into at, and all that
// can be made to the file at path at once. They are worked out from the text as
// it is now, whatever the client was last told.
func (s *server) fixActions(
	ctx context.Context, snap *navigation.Snapshot, path string, content []byte, at span, only []string,
) ([]codeAction, error) {
	quick, all := wanted(only, quickFix), wanted(only, sourceFixAll)
	if !quick && !all {
		return nil, nil
	}

	pkg, ok, err := snap.PackageOf(path)
	if err != nil || !ok {
		return nil, err
	}

	analysis, err := navigation.Analyze(ctx, pkg.View, pkg.Dir, navigation.PackageAnalyzers)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	if analysis == nil {
		return nil, err
	}

	if err != nil {
		s.logger.Error("the answer lacks the fixes of failed analyzers", "file", path, "err", err)
	}

	var actions []codeAction

	// The snapshot holds off the edits that would give a document a newer one.
	versions := s.diagnosis.versions()

	// action appends what makes changes, unless there is nothing to make.
	action := func(a codeAction, changes []types.Change) error {
		edit, err := s.editOfChanges(snap, pkg, changes, versions)
		if edit != nil {
			a.Edit = edit
			actions = append(actions, a)
		}

		return err
	}

	if quick {
		from, err := s.encoding.offset(content, at.Start)
		if err != nil {
			return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
		}

		to, err := s.encoding.offset(content, at.End)
		if err != nil {
			return nil, rpcError{Code: codeInvalidParams, Message: err.Error()}
		}

		reached := func(d navigation.Diagnostic) bool { return d.Path == path && d.Offset <= to && from <= d.End }

		for _, fix := range slices.Concat(analysis.Fixes(reached), s.diagnosis.fixesOfModule(path, content, reached)) {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}

			if len(actions) == maxQuickFixes {
				break
			}

			changes, blocker := navigation.VerifyFix(pkg.View, fix.Changes)
			if blocker != "" {
				s.logger.Debug("fix not offered", "file", path, "fix", fix.Title, "reason", blocker)
				continue
			}

			a := codeAction{Title: fix.Title, Kind: quickFix, Diagnostics: s.converted(content, []navigation.Diagnostic{fix.Finding})}

			err := action(a, changes)
			if err != nil {
				return nil, err
			}
		}
	}

	if all {
		changes, err := analysis.FixAll(ctx, path)
		if err != nil {
			return nil, err
		}

		err = action(codeAction{Title: "Fix all", Kind: sourceFixAll}, changes)
		if err != nil {
			return nil, err
		}
	}

	return actions, nil
}

// editOfChanges renders changes, made to the text of pkg, as the client takes
// them: nil when there is nothing to change or a generated file would be. A
// file that gofmt left as it is stays formatted.
func (s *server) editOfChanges(
	snap *navigation.Snapshot, pkg navigation.Package, changes []types.Change, versions map[string]int,
) (*workspaceEdit, error) {
	if len(changes) == 0 {
		return nil, nil //nolint:nilnil // nothing to change
	}

	byFile := make(map[string][]types.Change)
	for _, c := range changes {
		byFile[c.File] = append(byFile[c.File], c)
	}

	loaded := analyzers.FileContents(pkg.View.Workspace)
	edits := make(map[string][]textEdit, len(byFile))

	for path, of := range byFile {
		content, err := snap.ReadFile(path)
		if err != nil || !bytes.Equal(content, loaded[path]) {
			return nil, rpcError{Code: codeContentModified, Message: path + " changed on disk"}
		}

		if refactor.IsGeneratedSource(path, content) {
			return nil, nil //nolint:nilnil // not to be edited
		}

		edits[path], err = s.rewritten(content, of)
		if err != nil {
			return nil, err
		}
	}

	edit := s.editOfFiles(edits, versions)

	return &edit, nil
}

// keptFormatted returns after, gofmted when before is.
func keptFormatted(before, after []byte, crlf bool) ([]byte, error) {
	if crlf {
		before = bytes.ReplaceAll(before, []byte("\r\n"), []byte("\n"))
		after = bytes.ReplaceAll(after, []byte("\r\n"), []byte("\n"))
	}

	formatted, err := format.Source(before)
	if err == nil && bytes.Equal(formatted, before) {
		after, err = format.Source(after)
		if err != nil {
			return nil, err
		}
	}

	if crlf {
		after = bytes.ReplaceAll(after, []byte("\n"), []byte("\r\n"))
	}

	return after, nil
}
