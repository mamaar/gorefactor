// Package mutation generates mutants: small changes to a package's code that
// its tests should notice.
package mutation

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/types"
)

// Operator names the kind of change a mutant makes.
type Operator string

const (
	FlipComparison  Operator = "flip-comparison"  // < and <=, > and >=, == and !=
	SwapLogical     Operator = "swap-logical"     // && and ||
	NegateCondition Operator = "negate-condition" // of an if or a for
	SwapArithmetic  Operator = "swap-arithmetic"  // + and -, also in += and ++
	DropErrorCheck  Operator = "drop-error-check" // empties the body of if err != nil
	ZeroReturn      Operator = "zero-return"      // returns a zero value instead of a result
	DeleteStatement Operator = "delete-statement"
)

// Mutant is one change: the code between two offsets of a file replaced.
type Mutant struct {
	// ID is the file, the function, the operator and a hash of the change, with
	// a counter where those repeat. Edits elsewhere in the file do not alter it.
	ID       string
	Package  string // import path
	File     string // relative to the workspace root, slash-separated
	Func     string // Name or Type.Method
	Operator Operator
	Line     int
	Column   int
	Start    int // byte offsets of Original
	End      int
	Original string
	Mutated  string // empty for a deletion
	// LeavesUnused is set when the change, applied on its own, does not compile
	// because a variable, a label or an import has no use left.
	LeavesUnused bool

	operator int    // offset in Original of a + or - between two operands, or 0
	basic    string // the type of those operands if it is a basic one
}

// Generate returns the mutants of the function bodies in pkg's non-test files,
// by file and position, that type-check when applied on their own but for what
// LeavesUnused tells. Generated files and constant expressions are left alone.
// pkg must be type-checked.
func Generate(ws *types.Workspace, pkg *types.Package) ([]Mutant, error) {
	if pkg.TypesPkg == nil || pkg.TypesInfo == nil || len(pkg.ProductionErrs) > 0 {
		return nil, fmt.Errorf("%s does not type-check", pkg.ImportPath)
	}

	var found []*candidate

	for _, name := range slices.Sorted(maps.Keys(pkg.Files)) {
		file := pkg.Files[name]
		if !file.Generated {
			found = append(found, candidatesIn(ws.FileSet, pkg, file)...)
		}
	}

	found, err := typeChecked(ws, pkg, found)
	if err != nil {
		return nil, fmt.Errorf("check the mutants of %s: %w", pkg.ImportPath, err)
	}

	slices.SortStableFunc(found, func(a, b *candidate) int {
		return cmp.Or(cmp.Compare(a.file.Path, b.file.Path), cmp.Compare(a.Start, b.Start), cmp.Compare(a.End, b.End))
	})

	mutants := make([]Mutant, len(found))
	seen := make(map[string]int)

	for i, c := range found {
		rel, err := filepath.Rel(ws.RootPath, c.file.Path)
		if err != nil {
			return nil, fmt.Errorf("name the mutants of %s: %w", c.file.Path, err)
		}

		c.Package = pkg.ImportPath
		c.File = filepath.ToSlash(rel)
		c.ID = fmt.Sprintf("%s:%s:%s:%s", c.File, c.Func, c.Operator, changeHash(c.Original, c.Mutated))

		seen[c.ID]++
		if n := seen[c.ID]; n > 1 {
			c.ID += fmt.Sprintf("#%d", n)
		}

		mutants[i] = c.Mutant
	}

	return mutants, nil
}

// changeHash identifies a change whatever the layout of the code.
func changeHash(original, mutated string) string {
	normal := func(code string) string { return strings.Join(strings.Fields(code), " ") }
	sum := sha256.Sum256([]byte(normal(original) + "\x00" + normal(mutated)))

	return fmt.Sprintf("%x", sum[:4])
}
