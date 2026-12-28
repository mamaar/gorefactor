package refactor

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"regexp"
	"slices"
	"strconv"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/analyzers/srctext"
	"github.com/mamaar/gorefactor/pkg/types"
)

// inlinedDecl is the declaration one view takes the inlined body from.
type inlinedDecl struct {
	view *analysis.View
	file string
	text string // of the declaration
}

// inlineDecls records the declaration each view inlines. An inline whose
// views take different bodies is refused: a call site several configurations
// share has no single replacement.
type inlineDecls struct {
	name  string
	decls []inlinedDecl
}

func (d *inlineDecls) record(v *analysis.View, file, text string) {
	decl := inlinedDecl{view: v, file: file, text: text}
	for i := range d.decls {
		if d.decls[i].view == v {
			d.decls[i] = decl
			return
		}
	}

	d.decls = append(d.decls, decl)
}

// refuse stops the inline when two views recorded declarations that differ.
// The declaration is kept, so uses the views could not resolve do not block.
func (d *inlineDecls) refuse([]types.Blocker) error {
	for _, other := range d.decls {
		first := d.decls[0]
		if other.text == first.text {
			continue
		}

		return &types.RefactorError{
			Type: types.InvalidOperation,
			Message: fmt.Sprintf(
				"cannot inline %s: its declarations differ between build configurations (%s under %s, %s under %s), "+
					"so a call site they share has no single replacement",
				d.name, first.file, first.view.Config, other.file, other.view.Config),
		}
	}

	return nil
}

// unusedError matches a type error about an unused variable or import.
var unusedError = regexp.MustCompile(`^(.+):(\d+):\d+: (declared and not used: \S+|\S+ declared and not used|"[^"]+" imported(?: as \S+)? and not used)$`)

// reportInlineChecks reports the type checks of plan. What only the inlined
// calls used does not block it, but is left as skipped sites to remove by hand.
func (p *planTypeChecks) reportInlineChecks(plan *types.RefactoringPlan) {
	var unused []types.SkippedSite

	for _, c := range p.checks {
		c.result.NewErrors = slices.DeleteFunc(c.result.NewErrors, func(e string) bool {
			m := unusedError.FindStringSubmatch(e)
			if m == nil {
				return false
			}

			line, _ := strconv.Atoi(m[2]) // digits by the pattern
			site := types.SkippedSite{File: m[1], Line: line, Reason: m[3] + ": only the inlined call used it, remove it"}

			if !slices.Contains(unused, site) {
				unused = append(unused, site)
			}

			return true
		})
	}

	p.reportTypeChecks(plan)

	plan.SkippedSites = append(plan.SkippedSites, unused...)
}

// isAbsentTarget reports whether err says a view has no file or symbol for
// the request.
func isAbsentTarget(err error) bool {
	var re *types.RefactorError
	return errors.As(err, &re) && (re.Type == types.SymbolNotFound || re.Type == types.FileSystemError)
}

// inlineFunctionPlanner plans inline_function in one view: it inlines the
// requested function, or the declaration with its key in a view that lacks
// the requested file, at the calls the view resolves to it.
type inlineFunctionPlanner struct {
	viewIndexes
	inlineDecls
	planTypeChecks
	req types.InlineFunctionRequest
}

func (p *inlineFunctionPlanner) planIn(v *analysis.View, linked types.SymbolKeySet) (configResult, error) {
	ws := v.Workspace
	op := &InlineFunctionOperation{
		FunctionName: p.req.FunctionName,
		SourceFile:   p.req.SourceFile,
		TargetFiles:  p.targetFiles(ws),
		CallParen:    p.req.CallParen,
		CachedIndex:  p.indexOf(v),
		Parser:       v.Parser,
	}
	declared := declaredSymbolKeys(ws)

	err := op.Validate(ws)
	if err != nil {
		return configResult{}, fmt.Errorf("inline function operation validation failed: %w", err)
	}

	sym, err := op.functionSymbol(ws)
	if err != nil {
		return configResult{}, err
	}

	if sym == nil {
		sym = linkedFunction(ws, linked, op.FunctionName)
		if sym != nil {
			op.SourceFile = sym.File
		}
	}

	sym, err = op.target(ws)
	if err != nil {
		err = fmt.Errorf("failed to generate inline function plan: %w", err)
		if !isAbsentTarget(err) {
			return configResult{}, err
		}

		p.planned(v, nil)

		return configResult{absent: err, declared: declared}, nil
	}

	plan, err := op.Execute(ws)
	if err != nil {
		return configResult{}, fmt.Errorf("failed to generate inline function plan: %w", err)
	}

	p.record(v, sym.File, declText(ws, sym))
	p.verify(v, plan)
	op.dropAnalysis()
	p.planned(v, plan)

	return configResult{
		plan:     plan,
		changed:  keysOf([]*types.Symbol{sym}),
		reach:    reachOf(plan, []string{op.FunctionName}),
		declared: declared,
	}, nil
}

// targetFiles returns the request's target files, or every file of ws, test
// files included, when it names none.
func (p *inlineFunctionPlanner) targetFiles(ws *types.Workspace) []string {
	if len(p.req.TargetFiles) > 0 {
		return p.req.TargetFiles
	}
	var files []string

	for _, pkg := range ws.Packages {
		for _, f := range packageAllFiles(pkg) {
			files = append(files, f.Path)
		}
	}

	slices.Sort(files)

	return files
}

// linkedFunction returns the function of ws named name that a linked key
// names, or nil.
func linkedFunction(ws *types.Workspace, linked types.SymbolKeySet, name string) *types.Symbol {
	for _, key := range orderedKeys(linked) {
		sym := symbolForKey(ws, key)
		if sym != nil && sym.Kind == types.FunctionSymbol && sym.Name == name {
			return sym
		}
	}

	return nil
}

// inlineMethodPlanner plans inline_method in one view that includes the
// target file, or without one in every file of the view.
type inlineMethodPlanner struct {
	viewIndexes
	inlineDecls
	planTypeChecks
	req types.InlineMethodRequest
}

func (p *inlineMethodPlanner) planIn(v *analysis.View, _ types.SymbolKeySet) (configResult, error) {
	ws := v.Workspace
	op := &InlineMethodOperation{
		MethodName:   p.req.MethodName,
		SourceStruct: p.req.SourceStruct,
		TargetFiles:  p.targetFiles(ws),
		CallParen:    p.req.CallParen,
		Parser:       v.Parser,
	}
	p.indexOf(v) // type-checks the view

	err := op.Validate(ws)
	if err != nil {
		err = fmt.Errorf("inline method operation validation failed: %w", err)
		if !isAbsentTarget(err) {
			return configResult{}, err
		}

		p.planned(v, nil)
		// Linking a key cannot make the target file part of the view.
		return configResult{absent: err, declared: types.SymbolKeySet{}}, nil
	}

	sym, err := op.targetMethod(ws)
	if err != nil {
		return configResult{}, fmt.Errorf("failed to generate inline method plan: %w", err)
	}

	plan, err := op.Execute(ws)
	if err != nil {
		return configResult{}, fmt.Errorf("failed to generate inline method plan: %w", err)
	}

	if len(plan.Changes) > 0 { // without a call sym may be another struct's method
		p.record(v, sym.File, declText(ws, sym))
	}

	p.verify(v, plan)
	op.dropAnalysis()
	p.planned(v, plan)

	return configResult{
		plan:     plan,
		changed:  keysOf([]*types.Symbol{sym}),
		reach:    reachOf(plan, []string{op.MethodName}),
		declared: types.SymbolKeySet{},
	}, nil
}

// targetFiles returns the request's target file, or without one every file of
// ws, test files included, that names the method.
func (p *inlineMethodPlanner) targetFiles(ws *types.Workspace) []string {
	if p.req.TargetFile != "" {
		return []string{p.req.TargetFile}
	}

	var files []string

	for _, pkg := range ws.Packages {
		for _, f := range packageAllFiles(pkg) {
			if bytes.Contains(f.OriginalContent, []byte(p.req.MethodName)) {
				files = append(files, f.Path)
			}
		}
	}

	slices.Sort(files)

	return files
}

// declText returns the source of the function or method sym, or "".
func declText(ws *types.Workspace, sym *types.Symbol) string {
	file, _, err := ws.FindFile(sym.File)
	if err != nil {
		return ""
	}

	for _, d := range file.AST.Decls {
		decl, ok := d.(*ast.FuncDecl)
		if ok && decl.Name.Pos() == sym.Position {
			return srctext.NodeText(ws.FileSet, file.OriginalContent, decl)
		}
	}

	return ""
}
