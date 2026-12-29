package refactor

import (
	gotypes "go/types"
	"maps"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/types"
)

// zeroLiteral writes the empty literal of a struct or array type in the files
// that call a function.
type zeroLiteral struct {
	typ      gotypes.Type
	written  string // as the declaring file writes it
	declared *types.File
	files    map[string]*interfaceImports // by path
}

// newZeroLiteral is the literal of the type that typ means in file of pkg.
func newZeroLiteral(ws *types.Workspace, pkg *types.Package, file *types.File, typ string) (*zeroLiteral, error) {
	checked := typesPkgOf(pkg, file)
	if checked == nil {
		return nil, refuseSignature("the package has no type information")
	}

	value, err := gotypes.Eval(ws.FileSet, checked, file.AST.Name.End(), typ)
	if err != nil || !value.IsType() {
		return nil, refuseSignature("cannot tell what %s is here", typ)
	}

	return &zeroLiteral{typ: value.Type, written: typ, declared: file, files: make(map[string]*interfaceImports)}, nil
}

// in returns the literal as file writes it, or why it cannot.
func (z *zeroLiteral) in(ws *types.Workspace, file *types.File) (literal, reason string) {
	if file.Path == z.declared.Path {
		return z.written + "{}", ""
	}

	imports := z.files[file.Path]
	if imports == nil {
		imports = &interfaceImports{
			ws: ws, target: file.Package, file: file, taken: declaredNames(file.Package), names: make(map[string]string),
			external: strings.HasSuffix(file.AST.Name.Name, "_test") && file.AST.Name.Name != file.Package.Name,
		}
		z.files[file.Path] = imports
	}

	text, err := typeText(z.typ, imports)
	if err != nil {
		return "", "the call cannot name the zero value: " + err.Error()
	}

	importer := packagePathToImportPath(ws, file.Package.Path)

	for _, needed := range imports.needed {
		if !mayImport(importer, needed.path) {
			return "", "the call is in a package that may not import the internal package " + needed.path
		}
	}

	return text + "{}", ""
}

// importChanges adds to each file the imports its literals need.
func (z *zeroLiteral) importChanges(ws *types.Workspace) []types.Change {
	var changes []types.Change

	for _, path := range slices.Sorted(maps.Keys(z.files)) {
		imports := z.files[path]

		change := generateNeededImportsChange(ws, imports.file, imports.needed)
		if change != nil {
			changes = append(changes, *change)
		}
	}

	return changes
}
