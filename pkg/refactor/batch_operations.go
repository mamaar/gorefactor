package refactor

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"

	"github.com/mamaar/gorefactor/pkg/types"
)

// batchStep is one parsed batch step: the packages it refers to and how to plan it.
type batchStep struct {
	typ string
	// packages are the resolved packages the step refers to; an empty entry
	// stands for "any package" (the step is workspace-wide).
	packages []string
	// renamesPackage is set for steps that rename or move a package.
	renamesPackage bool
	plan           func() (*types.RefactoringPlan, error)
	// safeDelete is set instead of plan for a safe_delete step: all of a
	// batch's safe_delete steps are planned together.
	safeDelete *types.SafeDeleteRequest
}

// stepFields parses a step's JSON object. Values may be strings or numbers.
func stepFields(opStr string) (map[string]string, error) {
	var parsed map[string]any

	err := json.Unmarshal([]byte(opStr), &parsed)
	if err != nil {
		return nil, fmt.Errorf("failed to parse operation JSON: %w", err)
	}

	raw := make(map[string]string, len(parsed))

	for key, val := range parsed {
		switch v := val.(type) {
		case string:
			raw[key] = v
		case float64:
			raw[key] = strconv.FormatFloat(v, 'f', -1, 64)
		default:
			return nil, fmt.Errorf("failed to parse operation JSON: %q must be a string or number", key)
		}
	}

	return raw, nil
}

// parseSafeDelete parses a safe_delete step: symbol, source_file and an
// optional line.
func parseSafeDelete(ws *types.Workspace, raw map[string]string) (*types.SafeDeleteRequest, error) {
	req := &types.SafeDeleteRequest{Symbol: raw["symbol"], SourceFile: raw["source_file"]}
	if req.Symbol == "" || req.SourceFile == "" {
		return nil, fmt.Errorf("safe_delete needs symbol and source_file")
	}

	if !filepath.IsAbs(req.SourceFile) {
		req.SourceFile = filepath.Join(ws.RootPath, req.SourceFile)
	}

	if raw["line"] != "" {
		line, err := strconv.Atoi(raw["line"])
		if err != nil || line < 1 {
			return nil, fmt.Errorf("safe_delete line must be a positive integer, got %q", raw["line"])
		}

		req.Line = line
	}

	return req, nil
}

// parseStep parses one batch step, a JSON object with a "type" field. ws
// resolves package paths and is the workspace of the steps that plan in the
// default configuration only.
func (e *DefaultEngine) parseStep(ws *types.Workspace, opStr string) (*batchStep, error) {
	raw, err := stepFields(opStr)
	if err != nil {
		return nil, err
	}

	opType, ok := raw["type"]
	if !ok {
		return nil, fmt.Errorf("operation JSON missing 'type' field")
	}

	step := &batchStep{typ: opType}
	switch opType {
	case "rename_symbol":
		req := types.RenameSymbolRequest{
			SymbolName: raw["symbol"],
			NewName:    raw["new_name"],
			Scope:      types.WorkspaceScope,
		}

		pkg := raw["package"]
		if pkg != "" {
			req.Package = types.ResolvePackagePath(ws, pkg)
			req.Scope = types.PackageScope
		}

		step.packages = []string{req.Package}
		step.plan = func() (*types.RefactoringPlan, error) { return e.RenameSymbolAcrossConfigs(req) }
	case "move_symbol":
		req := types.MoveSymbolRequest{
			SymbolName:  raw["symbol"],
			FromPackage: types.ResolvePackagePath(ws, raw["from_package"]),
			ToPackage:   types.ResolvePackagePath(ws, raw["to_package"]),
			ToFile:      raw["to_file"],
		}
		step.packages = []string{resolveOptionalPackage(ws, raw["from_package"]), resolveOptionalPackage(ws, raw["to_package"])}
		step.plan = func() (*types.RefactoringPlan, error) { return e.MoveSymbolAcrossConfigs(req) }
	case "rename_package":
		dir, err := e.resolveStepPackage(ws, raw["package_path"])
		if err != nil {
			return nil, err
		}

		req := types.RenamePackageRequest{
			OldPackageName: raw["old_name"],
			NewPackageName: raw["new_name"],
			PackagePath:    dir,
			UpdateImports:  true,
		}
		step.packages = []string{dir}
		step.renamesPackage = true
		step.plan = func() (*types.RefactoringPlan, error) { return e.RenamePackage(ws, req) }
	case "move_package":
		dir, err := e.resolveStepPackage(ws, raw["source"])
		if err != nil {
			return nil, err
		}

		req := types.MovePackageRequest{
			SourcePackage: dir,
			TargetPackage: raw["target"],
			UpdateImports: true,
		}
		step.packages = []string{dir, resolveOptionalPackage(ws, raw["target"])}
		step.renamesPackage = true
		step.plan = func() (*types.RefactoringPlan, error) { return e.MovePackage(ws, req) }
	case "rename_method":
		req := types.RenameMethodRequest{
			TypeName:      raw["type_name"],
			MethodName:    raw["method_name"],
			NewMethodName: raw["new_method_name"],
			PackagePath:   resolveOptionalPackage(ws, raw["package_path"]),
		}
		step.packages = []string{req.PackagePath}
		step.plan = func() (*types.RefactoringPlan, error) { return e.RenameMethodAcrossConfigs(req) }
	case "rename_field":
		req := types.RenameFieldRequest{
			TypeName:     raw["type_name"],
			FieldName:    raw["field_name"],
			NewFieldName: raw["new_field_name"],
			PackagePath:  resolveOptionalPackage(ws, raw["package_path"]),
		}
		step.packages = []string{req.PackagePath}
		step.plan = func() (*types.RefactoringPlan, error) { return e.RenameFieldAcrossConfigs(req) }
	case "safe_delete":
		req, err := parseSafeDelete(ws, raw)
		if err != nil {
			return nil, err
		}

		pkg := ""

		_, sourcePkg, err := ws.FindFile(req.SourceFile)
		if err == nil {
			pkg = sourcePkg.Path
		}

		step.packages = []string{pkg}
		step.safeDelete = req
	default:
		return nil, fmt.Errorf("unknown operation type: %s", opType)
	}

	return step, nil
}

// findPackageStepConflict refuses a batch in which a step that renames or moves
// a package shares a package with another step, or any step is workspace-wide.
// Every step is planned against the unmodified workspace, so such steps can
// invalidate each other without their edits overlapping.
func findPackageStepConflict(steps []*batchStep) error {
	for i, a := range steps {
		if !a.renamesPackage {
			continue
		}

		for j, b := range steps {
			if i == j || (b.renamesPackage && j < i) {
				continue
			}

			for _, pa := range a.packages {
				for _, pb := range b.packages {
					if pa != "" && pb != "" && pa != pb {
						continue
					}

					lo, hi, first, second := i, j, a, b
					if j < i {
						lo, hi, first, second = j, i, b, a
					}

					what := fmt.Sprintf("both refer to package %q", pa)
					if pa == "" || pb == "" {
						what = "cannot be shown to touch different packages, as one names no package"
					}

					return &types.RefactorError{
						Type: types.InvalidOperation,
						Message: fmt.Sprintf(
							"step %d (%s) and step %d (%s) %s; a package rename or move invalidates other steps planned against the unmodified workspace, so run them as separate batch_operations calls",
							lo+1, first.typ, hi+1, second.typ, what),
					}
				}
			}
		}
	}

	return nil
}

// resolveStepPackage resolves a package the way the package operations do, so
// forms that name the same directory compare equal; a name that matches no
// source directory falls back to ResolvePackagePath.
func (e *DefaultEngine) resolveStepPackage(ws *types.Workspace, path string) (string, error) {
	if path == "" {
		return "", nil
	}

	dir, ok, err := findSourceDir(ws, e.set.Sources(), path)
	if err != nil {
		return "", fmt.Errorf("resolve step package: %w", err)
	}

	if !ok {
		return types.ResolvePackagePath(ws, path), nil
	}

	return dir, nil
}

func resolveOptionalPackage(ws *types.Workspace, path string) string {
	if path == "" {
		return ""
	}

	return types.ResolvePackagePath(ws, path)
}

// planSteps parses every step, refuses package-step conflicts, plans each step
// against ws and merges the plans. It fails on the first step that does not
// parse or plan, naming it by its position.
func (e *DefaultEngine) planSteps(ws *types.Workspace, steps []string) (*types.RefactoringPlan, error) {
	parsed := make([]*batchStep, 0, len(steps))
	for i, raw := range steps {
		step, err := e.parseStep(ws, raw)
		if err != nil {
			return nil, fmt.Errorf("step %d: %w", i+1, err)
		}

		parsed = append(parsed, step)
	}

	err := findPackageStepConflict(parsed)
	if err != nil {
		return nil, fmt.Errorf("plan steps: %w", err)
	}

	plans := make([]*types.RefactoringPlan, 0, len(parsed))

	deletes, err := e.planSafeDeletes(parsed)
	if err != nil {
		return nil, err
	}

	if deletes != nil {
		plans = append(plans, deletes)
	}

	for i, step := range parsed {
		if step.safeDelete != nil {
			continue
		}

		plan, err := step.plan()
		if err != nil {
			return nil, fmt.Errorf("step %d: %w", i+1, err)
		}

		plans = append(plans, plan)
	}

	return MergeStepPlans(plans)
}

// planSafeDeletes plans the safe_delete steps together, so a use inside code
// another of them deletes does not block. It returns nil when there are none.
func (e *DefaultEngine) planSafeDeletes(steps []*batchStep) (*types.RefactoringPlan, error) {
	var (
		reqs    []types.SafeDeleteRequest
		stepNos []int
	)

	for i, step := range steps {
		if step.safeDelete != nil {
			reqs = append(reqs, *step.safeDelete)
			stepNos = append(stepNos, i+1)
		}
	}

	if len(reqs) == 0 {
		return nil, nil
	}

	p := &safeDeleteBatchPlanner{&safeDeletePlanner{reqs: reqs, stepNos: stepNos}}

	plan, err := e.planAcrossConfigs(p)
	if err != nil {
		return nil, fmt.Errorf("plan safe deletes: %w", err)
	}

	return plan, nil
}

// BatchOperationOperation implements executing multiple operations atomically
type BatchOperationOperation struct {
	Request types.BatchOperationRequest
	engine  *DefaultEngine
}

func (op *BatchOperationOperation) Type() types.OperationType {
	return types.BatchOperations
}

func (op *BatchOperationOperation) Description() string {
	return fmt.Sprintf("Execute %d operations atomically", len(op.Request.Operations))
}

func (op *BatchOperationOperation) Validate(ws *types.Workspace) error {
	if len(op.Request.Operations) == 0 {
		return fmt.Errorf("no operations specified for batch execution")
	}

	return nil
}

func (op *BatchOperationOperation) Execute(ws *types.Workspace) (*types.RefactoringPlan, error) {
	plan, err := op.engine.planSteps(ws, op.Request.Operations)
	if err != nil {
		return nil, err
	}

	plan.Operations = []types.Operation{op}

	return plan, nil
}

func removeDuplicateStrings(strs []string) []string {
	keys := make(map[string]bool)
	var result []string

	for _, str := range strs {
		if !keys[str] {
			keys[str] = true
			result = append(result, str)
		}
	}

	return result
}
