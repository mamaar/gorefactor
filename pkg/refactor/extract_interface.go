package refactor

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	gotypes "go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// ExtractInterfaceOperation implements extracting an interface from a struct
type ExtractInterfaceOperation struct {
	SourceStruct  string
	InterfaceName string
	Methods       []string
	SourcePackage string
	TargetPackage string
	TargetFile    string // see types.ExtractInterfaceRequest
	Parser        *analysis.GoParser
}

func (op *ExtractInterfaceOperation) Validate(ws *types.Workspace) error {
	if op.SourceStruct == "" {
		return op.refuse("source struct cannot be empty")
	}

	if op.InterfaceName == "" {
		return op.refuse("interface name cannot be empty")
	}

	if len(op.Methods) == 0 {
		return op.refuse("methods list cannot be empty")
	}

	if !isValidGoIdentifierExtract(op.InterfaceName) {
		return op.refuse("invalid Go identifier: %s", op.InterfaceName)
	}

	_, err := op.sourcePackage(ws)

	return err
}

func (op *ExtractInterfaceOperation) Execute(ws *types.Workspace) (*types.RefactoringPlan, error) {
	source, err := op.sourcePackage(ws)
	if err != nil {
		return nil, err
	}

	if op.Parser != nil {
		op.Parser.EnsureTypeChecked(ws, source)
	}

	target, file, created, err := op.targetFile(ws, source)
	if err != nil {
		return nil, err
	}

	if declaredNames(target)[op.InterfaceName] {
		return nil, op.refuse("%s is already declared in %s", op.InterfaceName, rootRelative(ws, target.Path))
	}

	err = refuseDeclaredInLeftOut(ws, file, "", op.InterfaceName)
	if err != nil {
		return nil, err
	}

	methods, err := op.methodSet(source, target)
	if err != nil {
		return nil, err
	}

	imports := &interfaceImports{ws: ws, target: target, file: file, taken: declaredNames(target), names: make(map[string]string)}
	imports.taken[op.InterfaceName] = true

	decl, err := op.render(methods, imports)
	if err != nil {
		return nil, err
	}

	err = checkImports(ws, imports)
	if err != nil {
		return nil, err
	}

	// The declaration comes first: of two insertions at one offset, the later
	// one ends up in front.
	end := len(file.OriginalContent)
	changes := []types.Change{{
		File:        file.Path,
		Start:       end,
		End:         end,
		NewText:     "\n" + decl,
		Description: fmt.Sprintf("Create interface %s", op.InterfaceName),
	}}

	if !bytes.HasSuffix(file.OriginalContent, []byte("\n")) {
		changes[0].NewText = "\n\n" + decl
	}

	importChange := generateNeededImportsChange(ws, file, imports.needed)
	if importChange != nil {
		changes = append(changes, *importChange)
	}

	if created {
		changes = []types.Change{{
			File:        file.Path,
			NewText:     string(applyChangesInMemory(file.OriginalContent, changes)),
			Description: fmt.Sprintf("Create interface %s", op.InterfaceName),
		}}
	}

	plan := &types.RefactoringPlan{
		Operations:    []types.Operation{op},
		Changes:       changes,
		AffectedFiles: []string{file.Path},
		Impact: &types.ImpactAnalysis{
			AffectedFiles:    []string{file.Path},
			AffectedPackages: slices.Compact([]string{source.Path, target.Path}),
		},
		Reversible: true,
	}

	// A file that does not exist yet cannot be verified.
	if created {
		return plan, nil
	}

	var importer gotypes.Importer
	if op.Parser != nil {
		importer = op.Parser.Importer()
	}

	result := VerifyPlanTypesWithImporter(ws, plan, importer)
	if !result.OK() {
		return nil, op.refuse("the result does not compile: %s", strings.Join(result.NewErrors, "; "))
	}

	if result.Skipped != "" {
		return nil, op.refuse("the result could not be type-checked: %s", result.Skipped)
	}

	return plan, nil
}

func (op *ExtractInterfaceOperation) refuse(format string, args ...any) error {
	return &types.RefactorError{Type: types.InvalidOperation, Message: fmt.Sprintf(format, args...)}
}

// sourcePackage returns the package that declares the struct: the requested
// one, or else the only one.
func (op *ExtractInterfaceOperation) sourcePackage(ws *types.Workspace) (*types.Package, error) {
	paths := slices.Sorted(maps.Keys(ws.Packages))
	if op.SourcePackage != "" {
		paths = []string{types.ResolvePackagePath(ws, op.SourcePackage)}
	}

	var found []string

	for _, path := range paths {
		pkg := ws.Packages[path]
		if pkg == nil || pkg.Symbols == nil {
			continue
		}

		sym := pkg.Symbols.Types[op.SourceStruct]
		if sym != nil && sym.Kind == types.TypeSymbol {
			found = append(found, path)
		}
	}

	switch len(found) {
	case 0:
		return nil, &types.RefactorError{Type: types.SymbolNotFound, Message: "struct not found: " + op.SourceStruct}
	case 1:
		return ws.Packages[found[0]], nil
	}

	for i, path := range found {
		found[i] = rootRelative(ws, path)
	}

	return nil, op.refuse("struct %s is declared in several packages, pass package: %s", op.SourceStruct, strings.Join(found, ", "))
}

// targetFile returns interfaces.go of the target package. A package or file
// that does not exist yet (created) is made in memory only.
func (op *ExtractInterfaceOperation) targetFile(ws *types.Workspace, source *types.Package) (target *types.Package, file *types.File, created bool, err error) {
	if op.TargetFile != "" {
		file, pkg, err := ws.FindFile(op.TargetFile)
		if err != nil || pkg != source {
			return nil, nil, false, op.refuse("%s is no file of %s", op.TargetFile, source.ImportPath)
		}

		return pkg, file, false, nil
	}

	dir := source.Path
	if op.TargetPackage != "" {
		dir = types.ResolvePackagePath(ws, op.TargetPackage)
	}

	if ws.Packages[dir] == nil {
		dir, err = types.ResolveNewPackagePath(ws, dir)
		if err != nil {
			return nil, nil, false, fmt.Errorf("resolve target package: %w", err)
		}
	}

	move := &MoveSymbolOperation{Request: types.MoveSymbolRequest{
		ToFile:       filepath.Join(dir, "interfaces.go"),
		CreateTarget: true,
	}}

	return move.getOrCreateTargetFile(ws, dir)
}

// methodSet returns the requested methods of *SourceStruct, promoted ones included.
func (op *ExtractInterfaceOperation) methodSet(source, target *types.Package) ([]*gotypes.Func, error) {
	named := namedIn(source, op.SourceStruct)
	if named == nil {
		return nil, op.refuse("%s has no type information outside test files in %s", op.SourceStruct, source.ImportPath)
	}

	if named.TypeParams().Len() > 0 {
		return nil, op.refuse("%s is generic, which extract_interface does not support", op.SourceStruct)
	}

	methods := make([]*gotypes.Func, 0, len(op.Methods))

	for _, name := range op.Methods {
		obj, _, _ := gotypes.LookupFieldOrMethod(gotypes.NewPointer(named), true, source.TypesPkg, name)

		fn, ok := obj.(*gotypes.Func)
		if !ok {
			return nil, &types.RefactorError{
				Type:    types.SymbolNotFound,
				Message: fmt.Sprintf("method %s not found on struct %s", name, op.SourceStruct),
			}
		}

		if !fn.Exported() && target.Path != source.Path {
			return nil, op.refuse("method %s is unexported, so %s could not implement an interface of another package that has it", name, op.SourceStruct)
		}

		if slices.Contains(methods, fn) {
			return nil, op.refuse("method %s is listed twice", name)
		}

		methods = append(methods, fn)
	}

	return methods, nil
}

// render returns the interface declaration, with every type written as the
// target file has to name it.
func (op *ExtractInterfaceOperation) render(methods []*gotypes.Func, imports *interfaceImports) (string, error) {
	var b bytes.Buffer
	fmt.Fprintf(&b, "type %s interface {\n", op.InterfaceName)

	for _, fn := range methods {
		var sig bytes.Buffer
		gotypes.WriteSignature(&sig, fn.Signature(), imports.qualifier)

		expr, err := parser.ParseExpr("func" + sig.String())
		if err != nil {
			return "", op.refuse("the signature of %s cannot be written (%s): does its package compile?", fn.Name(), sig.String())
		}

		hidden := unexportedSelector(expr)
		if hidden != "" {
			return "", op.refuse("the signature of %s uses the unexported %s, which the target package cannot name", fn.Name(), hidden)
		}

		fmt.Fprintf(&b, "\t%s%s\n", fn.Name(), sig.String())
	}

	b.WriteString("}\n")

	return b.String(), nil
}

// unexportedSelector returns the first pkg.name in expr with an unexported
// name, or "".
func unexportedSelector(expr ast.Expr) string {
	hidden := ""

	ast.Inspect(expr, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if ok && hidden == "" && !sel.Sel.IsExported() {
			hidden = gotypes.ExprString(sel)
		}

		return hidden == ""
	})

	return hidden
}

// checkImports refuses imports the target package may not have.
func checkImports(ws *types.Workspace, imports *interfaceImports) error {
	importer := packagePathToImportPath(ws, imports.target.Path)

	var local []string

	for _, path := range slices.Sorted(maps.Keys(imports.names)) {
		if !mayImport(importer, path) {
			return refuseGenerating("%s may not import the internal package %s, whose types would be used", importer, path)
		}

		dir, ok := ws.ImportToPath[path]
		if !ok {
			continue
		}

		if ws.Packages[dir].Name == "main" {
			return refuseGenerating("types of the main package %s would be used, which cannot be imported", path)
		}

		local = append(local, dir)
	}

	cycle := importCycle(analysis.ImportGraph(ws).Union(), imports.target.Path, local, nil)
	if cycle == nil {
		return nil
	}

	for i, dir := range cycle {
		cycle[i] = rootRelative(ws, dir)
	}

	return refuseGenerating("the result would close an import cycle: %s", strings.Join(cycle, " -> "))
}

// interfaceImports picks the name by which file refers to each package.
type interfaceImports struct {
	ws     *types.Workspace
	target *types.Package
	file   *types.File
	taken  map[string]bool
	// external says file is of the external test package, which imports the
	// package of its folder like any other.
	external bool
	names    map[string]string // by import path
	needed   []neededImport
}

func (i *interfaceImports) qualifier(p *gotypes.Package) string {
	path := p.Path()
	if !i.external && path == packagePathToImportPath(i.ws, i.target.Path) {
		return ""
	}

	name, ok := i.names[path]
	if ok {
		return name
	}

	name = i.importedName(p)
	if name == "" {
		name = chooseImportName(i.ws, i.file, nil, path, p.Name(), i.taken)

		imp := neededImport{path: path}
		if name != lastPathSegment(path) {
			imp.alias = name
		}

		i.needed = append(i.needed, imp)
	}

	i.taken[name] = true
	i.names[path] = name

	return name
}

// importedName returns the name under which the file already imports p, or "".
func (i *interfaceImports) importedName(p *gotypes.Package) string {
	for _, imp := range i.file.AST.Imports {
		if strings.Trim(imp.Path.Value, "`\"") != p.Path() {
			continue
		}

		if imp.Name == nil {
			return p.Name()
		}

		if imp.Name.Name != "." && imp.Name.Name != "_" {
			return imp.Name.Name
		}
	}

	return ""
}
