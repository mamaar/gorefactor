package lsp

import (
	"context"
	"regexp"
	"strings"

	"github.com/mamaar/gorefactor/pkg/navigation"
)

var undefinedName = regexp.MustCompile(`^undefined: (\w+)$`)

// importFixes offers to import the package that an undefined name at the
// selection stands for.
func (s *server) importFixes(
	ctx context.Context, snap *navigation.Snapshot, path string, content []byte, within span, only []string,
) ([]codeAction, error) {
	if !wanted(only, quickFix) || !strings.HasSuffix(path, ".go") {
		return nil, nil
	}

	at, ok, err := s.selection(ctx, snap, path, content, within)
	if err != nil || !ok {
		return nil, err
	}

	var actions []codeAction

	for _, d := range at.errors() {
		m := undefinedName.FindStringSubmatch(d.Message)
		if m == nil || !at.selectsFrom(d.Offset) {
			continue
		}

		fixed, spec, err := snap.AddImport(ctx, path, m[1])
		if err != nil || spec == "" {
			return actions, err
		}

		after, err := grouped(path, content, fixed)
		if err != nil {
			return nil, err
		}

		edit := s.editOfFiles(map[string][]textEdit{path: s.lineEdits(content, string(after))}, s.diagnosis.versions())

		return append(actions, codeAction{
			Title: "Import " + spec, Kind: quickFix, Diagnostics: s.converted(snap, content, []navigation.Diagnostic{d}), Edit: &edit,
		}), nil
	}

	return actions, nil
}
