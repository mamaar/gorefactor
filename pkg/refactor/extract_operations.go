package refactor

import (
	"errors"
	"fmt"
	"go/ast"
	gotypes "go/types"
	"log/slog"
	"os"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/refactor/extractsig"
	"github.com/mamaar/gorefactor/pkg/types"
)

// ExtractMethodOperation implements extracting a method from a code block
type ExtractMethodOperation struct {
	SourceFile    string
	StartLine     int
	EndLine       int
	NewMethodName string
	TargetStruct  string
	Logger        *slog.Logger
	Parser        *analysis.GoParser
}

func (op *ExtractMethodOperation) Type() types.OperationType {
	return types.ExtractOperation
}

func (op *ExtractMethodOperation) Validate(ws *types.Workspace) error {
	if op.SourceFile == "" {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "source file cannot be empty",
		}
	}

	if op.NewMethodName == "" {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "method name cannot be empty",
		}
	}

	if op.StartLine > op.EndLine {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "start line must be before or equal to end line",
		}
	}

	if op.StartLine < 1 || op.EndLine < 1 {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "line numbers must be positive",
		}
	}

	_, _, err := ws.FindFile(op.SourceFile)
	if errors.Is(err, types.ErrFileNotFound) {
		return &types.RefactorError{
			Type:    types.FileSystemError,
			Message: fmt.Sprintf("source file not found: %s", op.SourceFile),
		}
	}

	if err != nil {
		return err
	}

	// Validate method name is a valid Go identifier
	if !isValidGoIdentifierExtract(op.NewMethodName) {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: fmt.Sprintf("invalid Go identifier: %s", op.NewMethodName),
		}
	}

	return nil
}

func (op *ExtractMethodOperation) resolveSourceFile(ws *types.Workspace) (*types.File, *types.Package, error) {
	file, pkg, err := ws.FindFile(op.SourceFile)
	if errors.Is(err, types.ErrFileNotFound) {
		return nil, nil, &types.RefactorError{
			Type:    types.FileSystemError,
			Message: fmt.Sprintf("source file not found: %s", op.SourceFile),
		}
	}

	if err != nil {
		return nil, nil, fmt.Errorf("resolve source file: %w", err)
	}

	return file, pkg, nil
}

// resolveReceiver decides what the extracted method's receiver is.
//
// Preferred: one of the captured variables already has the target struct's
// type, so it becomes the receiver instead of a parameter. Passing it both
// ways — which the old implementation did — produced a method whose parameter
// shadowed its own receiver.
//
// Otherwise the receiver has to be synthesized, and the only value of that
// type reachable from the call site is the enclosing method's own receiver.
// When there is no such value the extraction is refused rather than emitting
// a call on an identifier that does not exist.
func (op *ExtractMethodOperation) resolveReceiver(an *extractsig.Analysis) (*extractReceiver, error) {
	for i, p := range an.Params {
		if p.Type == op.TargetStruct || p.Type == "*"+op.TargetStruct {
			return &extractReceiver{decl: p.Name + " " + p.Type, name: p.Name, paramIdx: i}, nil
		}
	}

	fn := an.EnclosingFunc
	if fn == nil || fn.Recv == nil || len(fn.Recv.List) == 0 || len(fn.Recv.List[0].Names) == 0 || fn.Recv.List[0].Names[0].Name == "_" {
		return nil, fmt.Errorf("no value of type %s is available at the call site: the block captures none and the enclosing function has no named receiver", op.TargetStruct)
	}

	base := receiverBaseTypeName(fn.Recv.List[0].Type)
	if base != op.TargetStruct {
		return nil, fmt.Errorf("the enclosing function's receiver has type %s, not %s, so the new method could not be called there", base, op.TargetStruct)
	}

	recvName := fn.Recv.List[0].Names[0].Name

	return &extractReceiver{decl: recvName + " *" + op.TargetStruct, name: recvName, paramIdx: -1}, nil
}

// receiverBaseTypeName returns the bare type name of a receiver expression,
// unwrapping the pointer and any generic type parameter list.
func receiverBaseTypeName(expr ast.Expr) string {
	for {
		switch t := expr.(type) {
		case *ast.StarExpr:
			expr = t.X
		case *ast.IndexExpr:
			expr = t.X
		case *ast.IndexListExpr:
			expr = t.X
		case *ast.ParenExpr:
			expr = t.X
		case *ast.Ident:
			return t.Name
		default:
			return ""
		}
	}
}

func (op *ExtractMethodOperation) Execute(ws *types.Workspace) (*types.RefactoringPlan, error) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}

		logFile, _ := os.Create("/tmp/gorefactor-panic.log")
		if logFile != nil {
			_, _ = fmt.Fprintf(logFile, "PANIC in ExtractMethodOperation.Execute: %v\n", r)
			_, _ = fmt.Fprintf(logFile, "SourceFile: %s\n", op.SourceFile)
			_, _ = fmt.Fprintf(logFile, "StartLine: %d, EndLine: %d\n", op.StartLine, op.EndLine)
			_, _ = fmt.Fprintf(logFile, "NewMethodName: %s\n", op.NewMethodName)
			_, _ = fmt.Fprintf(logFile, "TargetStruct: %s\n", op.TargetStruct)
			_ = logFile.Close()
		}

		panic(fmt.Sprintf("ExtractMethodOperation panic: %v", r))
	}()

	sourceFile, sourcePackage, err := op.resolveSourceFile(ws)
	if err != nil {
		return nil, err
	}

	// Type-checking is lazy in this project: without this call the package
	// carries no TypesInfo and extractsig refuses outright.
	if op.Parser != nil {
		op.Parser.EnsureTypeChecked(ws, sourcePackage)
	}

	an, err := extractsig.Analyze(ws, sourcePackage, sourceFile, op.StartLine, op.EndLine)
	if err != nil {
		return nil, refuseExtraction("method", op.NewMethodName, err)
	}

	if selectionHasDefer(an.Stmts) {
		return nil, refuseExtraction("method", op.NewMethodName, errDeferInSelection)
	}

	recv, err := op.resolveReceiver(an)
	if err != nil {
		return nil, refuseExtraction("method", op.NewMethodName, err)
	}

	decl, call, err := renderExtraction(an, op.NewMethodName, recv)
	if err != nil {
		return nil, refuseExtraction("method", op.NewMethodName, err)
	}

	if op.Logger != nil {
		op.Logger.Info("extract method",
			"name", op.NewMethodName, "params", len(an.Params),
			"results", len(an.Results), "tail_returns", an.TailReturns)
	}

	// Reuse op.Parser's importer for verification, if there is one: it is
	// the same importer (see EnsureTypeChecked above) that already
	// type-checked ws, so package identity for anything it memoized stays
	// consistent with what verification sees. See buildVerifiedExtractPlan's
	// doc comment.
	var importer gotypes.Importer
	if op.Parser != nil {
		importer = op.Parser.Importer()
	}

	plan, err := buildVerifiedExtractPlan(ws, op, sourceFile, sourcePackage, an,
		op.StartLine, op.EndLine, "method", op.NewMethodName, decl, call, importer)
	if err != nil {
		return nil, err
	}

	plan.Warnings = parameterWarnings(an, op.NewMethodName, recv)

	return plan, nil
}

func (op *ExtractMethodOperation) Description() string {
	return fmt.Sprintf("Extract method '%s' from lines %d-%d in %s to %s",
		op.NewMethodName, op.StartLine, op.EndLine, op.SourceFile, op.TargetStruct)
}

// ExtractFunctionOperation implements extracting a function from a code block.
//
// Parser and Logger mirror ExtractMethodOperation: the parser is needed to
// type-check the source package on demand (type-checking is lazy, and
// extractsig refuses without type information).
type ExtractFunctionOperation struct {
	SourceFile      string
	StartLine       int
	EndLine         int
	NewFunctionName string
	Logger          *slog.Logger
	Parser          *analysis.GoParser
}

func (op *ExtractFunctionOperation) Type() types.OperationType {
	return types.ExtractOperation
}

func (op *ExtractFunctionOperation) Validate(ws *types.Workspace) error {
	if op.SourceFile == "" {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "source file cannot be empty",
		}
	}

	if op.NewFunctionName == "" {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "function name cannot be empty",
		}
	}

	if op.StartLine > op.EndLine {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "start line must be before or equal to end line",
		}
	}

	if op.StartLine < 1 || op.EndLine < 1 {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: "line numbers must be positive",
		}
	}

	_, _, err := op.resolveSourceFile(ws)
	if err != nil {
		return err
	}

	if !isValidGoIdentifierExtract(op.NewFunctionName) {
		return &types.RefactorError{
			Type:    types.InvalidOperation,
			Message: fmt.Sprintf("invalid Go identifier: %s", op.NewFunctionName),
		}
	}

	return nil
}

func (op *ExtractFunctionOperation) resolveSourceFile(ws *types.Workspace) (*types.File, *types.Package, error) {
	file, pkg, err := ws.FindFile(op.SourceFile)
	if errors.Is(err, types.ErrFileNotFound) {
		return nil, nil, &types.RefactorError{
			Type:    types.FileSystemError,
			Message: fmt.Sprintf("source file not found: %s", op.SourceFile),
		}
	}

	if err != nil {
		return nil, nil, fmt.Errorf("resolve source file: %w", err)
	}

	return file, pkg, nil
}

func (op *ExtractFunctionOperation) Execute(ws *types.Workspace) (*types.RefactoringPlan, error) {
	sourceFile, sourcePackage, err := op.resolveSourceFile(ws)
	if err != nil {
		return nil, err
	}

	// Type-checking is lazy in this project: without this call the package
	// carries no TypesInfo and extractsig refuses outright.
	if op.Parser != nil {
		op.Parser.EnsureTypeChecked(ws, sourcePackage)
	}

	an, err := extractsig.Analyze(ws, sourcePackage, sourceFile, op.StartLine, op.EndLine)
	if err != nil {
		return nil, refuseExtraction("function", op.NewFunctionName, err)
	}

	if selectionHasDefer(an.Stmts) {
		return nil, refuseExtraction("function", op.NewFunctionName, errDeferInSelection)
	}

	decl, call, err := renderExtraction(an, op.NewFunctionName, nil)
	if err != nil {
		return nil, refuseExtraction("function", op.NewFunctionName, err)
	}

	if op.Logger != nil {
		op.Logger.Info("extract function",
			"name", op.NewFunctionName, "params", len(an.Params),
			"results", len(an.Results), "tail_returns", an.TailReturns)
	}

	// Reuse op.Parser's importer for verification, if there is one: it is
	// the same importer (see EnsureTypeChecked above) that already
	// type-checked ws, so package identity for anything it memoized stays
	// consistent with what verification sees. See buildVerifiedExtractPlan's
	// doc comment.
	var importer gotypes.Importer
	if op.Parser != nil {
		importer = op.Parser.Importer()
	}

	plan, err := buildVerifiedExtractPlan(ws, op, sourceFile, sourcePackage, an,
		op.StartLine, op.EndLine, "function", op.NewFunctionName, decl, call, importer)
	if err != nil {
		return nil, err
	}

	plan.Warnings = parameterWarnings(an, op.NewFunctionName, nil)

	return plan, nil
}

func (op *ExtractFunctionOperation) Description() string {
	return fmt.Sprintf("Extract function '%s' from lines %d-%d in %s",
		op.NewFunctionName, op.StartLine, op.EndLine, op.SourceFile)
}

// isValidGoIdentifier checks if identifier is valid
// Note: This is already defined in operations.go, but we need it here too
func isValidGoIdentifierExtract(name string) bool {
	if name == "" {
		return false
	}

	// Check first character
	first := rune(name[0])
	if (first < 'a' || first > 'z') && (first < 'A' || first > 'Z') && first != '_' {
		return false
	}

	// Check remaining characters
	for _, r := range name[1:] {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}

	return true
}
