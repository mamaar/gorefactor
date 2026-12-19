package refactor

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/types"
)

// InlineMethodOperation implements inlining a method call with its implementation
type InlineMethodOperation struct {
	MethodName   string
	SourceStruct string
	TargetFile   string
	Parser       *analysis.GoParser
}

// dropAnalysis forgets the parser the operation planned with.
func (op *InlineMethodOperation) dropAnalysis() { op.Parser = nil }

func (op *InlineMethodOperation) Type() types.OperationType {
	return types.InlineOperation
}

func (op *InlineMethodOperation) Validate(ws *types.Workspace) error {
	if op.MethodName == "" {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "method name cannot be empty",
		}
	}

	if op.SourceStruct == "" {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "source struct cannot be empty",
		}
	}

	if op.TargetFile == "" {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "target file cannot be empty",
		}
	}

	_, _, err := ws.FindFile(op.TargetFile)
	if errors.Is(err, types.ErrFileNotFound) {
		return &types.RefactorError{
			Type:    types.FileSystemError,
			Message: fmt.Sprintf("target file not found: %s", op.TargetFile),
		}
	}

	if err != nil {
		return err
	}

	_, err = op.targetMethod(ws)

	return err
}

func (op *InlineMethodOperation) Execute(ws *types.Workspace) (*types.RefactoringPlan, error) {
	methodSymbol, err := op.targetMethod(ws)
	if err != nil {
		return nil, err
	}

	in, err := newInlinee(ws, methodSymbol, op.Parser)
	if err != nil {
		return nil, err
	}

	caller, err := op.caller(ws)
	if err != nil {
		return nil, err
	}

	changes, warnings, err := in.inlineIn(caller, "method")
	if err != nil {
		return nil, err
	}

	return &types.RefactoringPlan{
		Operations:    []types.Operation{op},
		Changes:       changes,
		AffectedFiles: []string{op.TargetFile},
		Impact: &types.ImpactAnalysis{
			AffectedFiles:    []string{op.TargetFile},
			AffectedPackages: []string{caller.pkg.Path},
		},
		Reversible: false, // Inlining is typically not easily reversible
		Warnings:   warnings,
	}, nil
}

// caller returns the target file, whose method calls must be resolved.
func (op *InlineMethodOperation) caller(ws *types.Workspace) (*evaluator, error) {
	e, err := newEvaluator(ws, op.TargetFile, op.Parser)
	if err != nil {
		return nil, err
	}

	if e.typesPkg == e.pkg.ExternalTestTypesPkg && e.pkg.ExternalTestTypesInfo == nil {
		return nil, &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: fmt.Sprintf("package %s of %s has type errors", e.file.AST.Name.Name, relToRoot(ws, op.TargetFile)),
		}
	}

	return e, nil
}

func (op *InlineMethodOperation) Description() string {
	return fmt.Sprintf("Inline method '%s' from %s into %s", op.MethodName, op.SourceStruct, op.TargetFile)
}

// targetMethod returns the method to inline. When several types share the
// struct's name, it is the one whose method the target file calls; calls to
// more than one are refused.
func (op *InlineMethodOperation) targetMethod(ws *types.Workspace) (*types.Symbol, error) {
	candidates, err := op.methodsNamed(ws)
	if err != nil {
		return nil, err
	}

	if len(candidates) == 1 {
		return candidates[0], nil
	}

	caller, err := op.caller(ws)
	if err != nil {
		return nil, err
	}

	var called []*types.Symbol
	var files []string

	for _, m := range candidates {
		in, err := newInlinee(ws, m, op.Parser)
		if err != nil {
			return nil, err
		}

		if len(in.callsIn(caller)) > 0 {
			called = append(called, m)
			files = append(files, relToRoot(ws, m.File))
		}
	}

	switch len(called) {
	case 0:
		return candidates[0], nil // without a call any of them plans no change
	case 1:
		return called[0], nil
	}

	return nil, &types.RefactorError{
		Type: types.InvalidOperation,
		Message: fmt.Sprintf("%s.%s is ambiguous: %s calls the methods declared in %s; inline the calls of one of them by hand",
			op.SourceStruct, op.MethodName, relToRoot(ws, op.TargetFile), strings.Join(files, " and ")),
	}
}

// methodsNamed returns the methods MethodName of every type named SourceStruct,
// in file order, or an error when there is none.
func (op *InlineMethodOperation) methodsNamed(ws *types.Workspace) ([]*types.Symbol, error) {
	var methods []*types.Symbol
	structFound := false

	for _, pkg := range ws.Packages {
		if pkg.Symbols == nil {
			continue
		}

		structFound = structFound || pkg.Symbols.Types[op.SourceStruct] != nil

		for _, m := range pkg.Symbols.Methods[op.SourceStruct] {
			if m.Name == op.MethodName {
				methods = append(methods, m)
			}
		}
	}

	if !structFound {
		return nil, &types.RefactorError{
			Type:    types.SymbolNotFound,
			Message: fmt.Sprintf("package containing struct %s not found", op.SourceStruct),
		}
	}

	if len(methods) == 0 {
		return nil, &types.RefactorError{
			Type:    types.SymbolNotFound,
			Message: fmt.Sprintf("method %s not found on struct %s", op.MethodName, op.SourceStruct),
		}
	}

	slices.SortFunc(methods, func(a, b *types.Symbol) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Position, b.Position))
	})

	return methods, nil
}

// InlineFunctionOperation implements inlining a function
type InlineFunctionOperation struct {
	FunctionName string
	SourceFile   string
	TargetFiles  []string

	// CachedIndex, when set, finds the references that are no plain call.
	CachedIndex *analysis.ReferenceIndex
	Parser      *analysis.GoParser
}

// dropAnalysis forgets what the operation planned with.
func (op *InlineFunctionOperation) dropAnalysis() { op.CachedIndex, op.Parser = nil, nil }

func (op *InlineFunctionOperation) Type() types.OperationType {
	return types.InlineOperation
}

func (op *InlineFunctionOperation) Validate(ws *types.Workspace) error {
	if op.FunctionName == "" {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "function name cannot be empty",
		}
	}

	if op.SourceFile == "" {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "source file cannot be empty",
		}
	}

	if len(op.TargetFiles) == 0 {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "target files cannot be empty",
		}
	}

	return nil
}

func (op *InlineFunctionOperation) Execute(ws *types.Workspace) (*types.RefactoringPlan, error) {
	sym, err := op.target(ws)
	if err != nil {
		return nil, err
	}

	in, err := newInlinee(ws, sym, op.Parser)
	if err != nil {
		return nil, err
	}

	var changes []types.Change
	var warnings []string
	affectedFiles := make([]string, 0)

	for _, targetFile := range op.TargetFiles {
		// A bare call can only name the function from inside its own package.
		_, targetPackage, err := ws.FindFile(targetFile)
		if err != nil && !errors.Is(err, types.ErrFileNotFound) {
			return nil, fmt.Errorf("find target file: %w", err)
		}

		if targetPackage != in.pkg {
			continue
		}

		caller, err := newEvaluator(ws, targetFile, op.Parser)
		if err != nil {
			return nil, err
		}

		edits, left, err := in.inlineIn(caller, "function")
		if err != nil {
			return nil, err
		}

		changes = append(changes, edits...)
		warnings = append(warnings, left...)

		if len(edits) > 0 {
			affectedFiles = append(affectedFiles, targetFile)
		}
	}

	references, err := op.references(ws, sym)
	if err != nil {
		return nil, err
	}

	if len(changes) == 0 && references > 0 {
		return nil, &types.RefactorError{
			Type: types.InvalidOperation,
			Message: fmt.Sprintf("cannot inline %s: it has %d references, but none is a direct call from the same package in the target files",
				op.FunctionName, references),
		}
	}

	var affectedPackages []string

	for _, file := range affectedFiles {
		pkg := findPackageForFile(ws, file)
		if pkg != nil {
			affectedPackages = append(affectedPackages, pkg.Path)
		}
	}

	return &types.RefactoringPlan{
		Operations:    []types.Operation{op},
		Changes:       changes,
		AffectedFiles: affectedFiles,
		Impact: &types.ImpactAnalysis{
			AffectedFiles:    affectedFiles,
			AffectedPackages: affectedPackages,
		},
		Reversible: false,
		Warnings:   warnings,
	}, nil
}

func (op *InlineFunctionOperation) Description() string {
	return fmt.Sprintf("Inline function '%s' from %s into [%s]",
		op.FunctionName, op.SourceFile, strings.Join(op.TargetFiles, " "))
}

// functionSymbol returns the function to inline, or nil when the package
// holding op.SourceFile declares no such function.
func (op *InlineFunctionOperation) functionSymbol(ws *types.Workspace) (*types.Symbol, error) {
	_, pkg, err := ws.FindFile(op.SourceFile)
	if errors.Is(err, types.ErrFileNotFound) {
		return nil, nil //nolint:nilnil // nil is documented as no such function
	}

	if err != nil || pkg.Symbols == nil {
		return nil, err
	}

	return pkg.Symbols.Functions[op.FunctionName], nil
}

// target returns the function to inline, or an error when there is none.
func (op *InlineFunctionOperation) target(ws *types.Workspace) (*types.Symbol, error) {
	sym, err := op.functionSymbol(ws)
	if err != nil {
		return nil, fmt.Errorf("find function implementation: %w", err)
	}

	if sym == nil {
		return nil, &types.RefactorError{
			Type:    types.SymbolNotFound,
			Message: fmt.Sprintf("function implementation not found: %s", op.FunctionName),
		}
	}

	return sym, nil
}

// references returns the number of uses of sym, or 0 without an index.
func (op *InlineFunctionOperation) references(ws *types.Workspace, sym *types.Symbol) (int, error) {
	if op.CachedIndex == nil {
		return 0, nil
	}

	refs, err := quietResolver(ws).FindReferencesIndexed(sym, op.CachedIndex)
	if err != nil {
		return 0, fmt.Errorf("find references of %s: %w", op.FunctionName, err)
	}

	return len(refs), nil
}
