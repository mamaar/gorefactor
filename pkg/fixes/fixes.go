// Package fixes picks among the fixes that analyzers suggest, and checks that
// the result type-checks.
package fixes

import (
	"fmt"
	gotypes "go/types"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

// Item is a finding that has a fix.
type Item struct {
	Analyzer string `json:"analyzer"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Message  string `json:"message"`
}

// Skipped is a fix left out, and why.
type Skipped struct {
	Item

	Reason string `json:"reason"`
}

// editKey identifies a text edit for deduplication.
type editKey struct {
	file       string
	start, end int
	text       string
}

// acceptedEdit is an edit already chosen for the plan, with its origin for
// overlap messages.
type acceptedEdit struct {
	editKey

	origin string
}

// Selection picks, in analyzer order, the first suggested fix of each
// diagnostic, dropping fixes in generated files and fixes that overlap one
// already accepted.
type Selection struct {
	ws        *types.Workspace
	generated map[string]bool
	accepted  []acceptedEdit
	Picks     []Pick
	Skipped   []Skipped
	// SkippedPackages are packages left unanalyzed for type errors.
	SkippedPackages []string
}

// Pick is a selected fix with all of its edits, including any a duplicate
// in an earlier fix makes redundant, so it can be checked alone.
type Pick struct {
	Item Item
	Diag analysis.Diagnostic
}

// touchesFileIn reports whether text names a file the fix edits.
func (p Pick) touchesFileIn(ws *types.Workspace, text string) bool {
	return slices.ContainsFunc(p.Diag.SuggestedFixes[0].TextEdits, func(e analysis.TextEdit) bool {
		return strings.Contains(text, ws.FileSet.PositionFor(e.Pos, false).Filename)
	})
}

func (s *Selection) Items() []Item {
	items := make([]Item, len(s.Picks))
	for i, p := range s.Picks {
		items[i] = p.Item
	}

	return items
}

func (s *Selection) Add(analyzer string, diags []analysis.Diagnostic) {
	for _, d := range diags {
		if len(d.SuggestedFixes) == 0 {
			continue
		}

		pos := s.ws.FileSet.PositionFor(d.Pos, false)

		item := Item{Analyzer: analyzer, File: s.Relative(pos.Filename), Line: pos.Line, Message: d.Message}
		fix := d.SuggestedFixes[0]

		if file := s.generatedFileOf(fix); file != "" {
			s.Skipped = append(s.Skipped, Skipped{item, "generated file " + s.Relative(file)})
			continue
		}

		fresh, origin, conflict := s.classify(fix)
		if conflict {
			s.Skipped = append(s.Skipped, Skipped{item, fmt.Sprintf("overlaps %s; run again", origin)})
			continue
		}

		if len(fresh) == 0 {
			continue
		}

		for _, key := range fresh {
			s.accepted = append(s.accepted, acceptedEdit{key, fmt.Sprintf("%s fix at %s:%d", analyzer, item.File, item.Line)})
		}

		s.Picks = append(s.Picks, Pick{item, d})
	}
}

func (s *Selection) generatedFileOf(fix analysis.SuggestedFix) string {
	for _, e := range fix.TextEdits {
		file := s.ws.FileSet.PositionFor(e.Pos, false).Filename
		if s.generated[file] {
			return file
		}
	}

	return ""
}

// classify returns the fix's edits that are not already accepted verbatim, or
// the origin of the accepted fix one of them overlaps.
func (s *Selection) classify(fix analysis.SuggestedFix) (fresh []editKey, origin string, conflict bool) {
	for _, e := range fix.TextEdits {
		start, end := analyzers.EditRange(s.ws.FileSet, e)
		key := editKey{start.Filename, start.Offset, end.Offset, string(e.NewText)}

		duplicate := false

		for _, a := range s.accepted {
			if a.editKey == key {
				duplicate = true
				break
			}

			if a.file == key.file && (a.start == key.start || (a.start < key.end && key.start < a.end)) {
				return nil, a.origin, true
			}
		}

		if !duplicate {
			fresh = append(fresh, key)
		}
	}

	return fresh, "", false
}

func (s *Selection) Relative(file string) string {
	rel, err := filepath.Rel(s.ws.RootPath, file)
	if err != nil {
		return file
	}

	return rel
}

// Verified returns the edits of the selected fixes, with the imports
// they leave unused removed. If the merged edits do not type-check, each fix is
// checked alone with its complete edits and the failing ones are skipped; fixes
// that still fail together are skipped file by file.
func (s *Selection) Verified(importer gotypes.Importer) []types.Change {
	v := &verifier{ws: s.ws, importer: importer}

	changes, res := v.check(s.Picks)
	if res.Blocker() == "" {
		return changes
	}

	var kept []Pick

	for _, p := range s.Picks {
		_, res := v.check([]Pick{p})

		blocker := res.Blocker()
		if blocker != "" {
			s.Skipped = append(s.Skipped, Skipped{p.Item, blocker})
			continue
		}

		kept = append(kept, p)
	}

	for len(kept) > 0 {
		changes, res := v.check(kept)

		blocker := res.Blocker()
		if blocker == "" {
			s.Picks = kept
			return changes
		}

		kept = s.refuseFilesIn(kept, blocker)
	}

	s.Picks = nil

	return nil
}

// refuseFilesIn skips the fixes that edit a file the blocker names, or all of
// them if it names none, and returns the rest.
func (s *Selection) refuseFilesIn(picks []Pick, blocker string) []Pick {
	var kept []Pick

	for _, p := range picks {
		if p.touchesFileIn(s.ws, blocker) {
			s.Skipped = append(s.Skipped, Skipped{p.Item, blocker})
			continue
		}

		kept = append(kept, p)
	}

	if len(kept) < len(picks) {
		return kept
	}

	for _, p := range picks {
		s.Skipped = append(s.Skipped, Skipped{p.Item, blocker})
	}

	return nil
}

// verifier type-checks sets of fixes against the workspace.
type verifier struct {
	ws       *types.Workspace
	importer gotypes.Importer
}

// changes returns the picks' edits as plan changes, identical ones once.
func (v *verifier) changes(picks []Pick) []types.Change {
	var changes []types.Change

	seen := make(map[editKey]bool)

	for _, p := range picks {
		for _, c := range analyzers.DiagnosticsToChanges(v.ws.FileSet, []analysis.Diagnostic{p.Diag}) {
			key := editKey{c.File, c.Start, c.End, c.NewText}
			if !seen[key] {
				seen[key] = true

				changes = append(changes, c)
			}
		}
	}

	return changes
}

// check verifies the picks together.
func (v *verifier) check(picks []Pick) ([]types.Change, *refactor.TypeCheckResult) {
	return Verify(v.ws, v.importer, v.changes(picks))
}

// Verify type-checks changes against ws. Imports they leave unused are removed
// first, as go fix does, and are among the changes returned.
func Verify(ws *types.Workspace, importer gotypes.Importer, changes []types.Change) ([]types.Change, *refactor.TypeCheckResult) {
	verify := func(changes []types.Change) *refactor.TypeCheckResult {
		return refactor.VerifyPlanTypesWithImporter(ws, analyzers.ChangesToPlan(changes), importer)
	}

	changes = analyzers.FillOldText(ws, changes)
	res := verify(changes)

	removals := UnusedImportRemovals(ws, changes, res.NewErrors)
	if len(removals) == 0 {
		return changes, res
	}

	changes = analyzers.FillOldText(ws, slices.Concat(changes, removals))

	return changes, verify(changes)
}

func generatedFiles(ws *types.Workspace) map[string]bool {
	generated := make(map[string]bool)

	for _, pkg := range ws.Packages {
		for _, f := range pkg.Files {
			generated[f.Path] = generated[f.Path] || f.Generated
		}

		for _, f := range pkg.TestFiles {
			generated[f.Path] = generated[f.Path] || f.Generated
		}
	}

	return generated
}

// New returns an empty selection of fixes to files of ws.
func New(ws *types.Workspace) *Selection {
	return &Selection{ws: ws, generated: generatedFiles(ws)}
}

// Merged returns the edits of the picks as they are, identical ones once.
func (s *Selection) Merged() []types.Change {
	return (&verifier{ws: s.ws}).changes(s.Picks)
}
