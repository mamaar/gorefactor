package navigation

import (
	"context"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/refactor"
)

// CanFill reports whether the literal or the switch whose brace is at offset of
// the file at path lacks fields or cases, see refactor.CanFill.
func (s *Snapshot) CanFill(ctx context.Context, path string, offset int) (bool, error) {
	src, done, err := s.n.source(ctx, path)
	if err != nil {
		return false, err
	}
	defer done()

	pos := src.fset.File(src.file.FileStart).Pos(offset)

	return refactor.CanFill(src.info, src.pkg, src.file, pos, s.declaresTogether), nil
}

// CanDeclareMember reports whether what is selected at offset of the file at
// path can be declared, see refactor.CanDeclareMember.
func (s *Snapshot) CanDeclareMember(ctx context.Context, path string, offset int) (bool, error) {
	src, done, err := s.n.source(ctx, path)
	if err != nil {
		return false, err
	}
	defer done()

	roots := s.ModuleRoots()
	declaredHere := func(pos token.Pos) bool {
		file := src.fset.Position(pos).Filename

		return slices.ContainsFunc(roots, func(root string) bool {
			return strings.HasPrefix(file, root+string(filepath.Separator))
		})
	}

	pos := src.fset.File(src.file.FileStart).Pos(offset)

	return refactor.CanDeclareMember(src.info, src.pkg, src.file, pos, declaredHere), nil
}

// declaresTogether reports whether one type has methods of all the names, as
// far as the syntax tells: promoted ones are not seen.
func (s *Snapshot) declaresTogether(methods []string) bool {
	var common map[string]bool

	for _, name := range methods {
		of := map[string]bool{}

		for _, fn := range s.MethodDecls(name) {
			receiver := types.ExprString(fn.Recv.List[0].Type)
			receiver, _, _ = strings.Cut(strings.TrimPrefix(receiver, "*"), "[")

			if common == nil || common[receiver] {
				of[receiver] = true
			}
		}

		common = of
	}

	return len(common) > 0
}
