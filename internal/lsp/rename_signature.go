package lsp

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/mamaar/gorefactor/pkg/navigation"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

// signatureText is the signature a rename on its func keyword edits.
type signatureText struct {
	refactor.Signature
	path string
	span span
}

// signatureAt returns the signature whose func keyword is at p; found is false
// when p is at none.
func (s *server) signatureAt(snap *navigation.Snapshot, p renameParams) (at signatureText, found bool, err error) {
	path, offset, err := s.place(snap, p.TextDocument.URI, p.Position)
	if err != nil || !strings.HasSuffix(path, ".go") {
		return at, false, err
	}

	content, err := snap.ReadFile(path)
	if err != nil {
		return at, false, fmt.Errorf("read the file asked about: %w", err)
	}

	sig, found, err := refactor.SignatureAt(content, offset)

	switch {
	case err != nil:
		return at, true, refused(err)
	case !found:
		return at, false, nil
	case rootOf(snap.ModuleRoots(), path) == "":
		return at, true, refused(fmt.Errorf("cannot change %s: it is outside the workspace", filepath.Base(path)))
	case refactor.IsGeneratedSource(path, content):
		return at, true, refused(errors.New("cannot change the signature: it is declared in a generated file"))
	}

	of := s.span(content, navigation.Location{Path: path, Offset: sig.From, End: sig.To})

	return signatureText{Signature: sig, path: path, span: of}, true, nil
}

// editSignature answers a rename of the signature at to text.
func (s *server) editSignature(ctx context.Context, snap *navigation.Snapshot, at signatureText, text string) (any, error) {
	target := &navigation.Target{Name: at.Name, Declared: navigation.Location{Path: at.path}}
	if at.Receiver != "" {
		target.Kind, target.Type = navigation.MethodName, at.Receiver
	}

	return s.refactorEdit(ctx, snap, at.path, &refactoring{signature: target, prepare: planned(
		func(engine *refactor.DefaultEngine, ws *types.Workspace) (*types.RefactoringPlan, error) {
			return engine.EditSignature(ws, at.path, at.From, text)
		})})
}
