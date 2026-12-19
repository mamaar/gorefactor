package booleanbranch

import (
	"bytes"
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"reflect"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/filedata"
	"github.com/mamaar/gorefactor/pkg/analyzers/srctext"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// Result is the typed result returned for MCP consumption.
type Result struct {
	File             string   `json:"file"`
	Line             int      `json:"line"`
	Column           int      `json:"column"`
	Function         string   `json:"function"`
	SourceVariable   string   `json:"source_variable"`
	BooleanVariables []string `json:"boolean_variables"`
	BranchCount      int      `json:"branch_count"`
	Suggestion       string   `json:"suggestion"`
	// Reason says why no fix is offered; empty when there is one.
	Reason string `json:"reason,omitempty"`

	booleansRemoved []string
	switchCases     int
}

// FixResult holds metadata about a boolean branching fix.
type FixResult struct {
	BooleansRemoved []string `json:"booleans_removed"`
	SwitchCases     int      `json:"switch_cases"`
}

// CollectFixResults extracts fix metadata from results for MCP handlers.
func CollectFixResults(results []*Result) []*FixResult {
	var out []*FixResult
	for _, r := range results {
		out = append(out, &FixResult{
			BooleansRemoved: r.booleansRemoved,
			SwitchCases:     r.switchCases,
		})
	}

	return out
}

// config holds analyzer configuration.
type config struct {
	minBranches int
}

// Option is a functional option for NewAnalyzer.
type Option func(*config)

// WithMinBranches sets the minimum number of boolean branches from the same
// source expression required to trigger a violation.
func WithMinBranches(n int) Option {
	return func(c *config) {
		c.minBranches = n
	}
}

// Analyzer is the default boolean branching analyzer with minBranches=2.
var Analyzer = NewAnalyzer()

// NewAnalyzer creates a new boolean branching analyzer with the given options.
func NewAnalyzer(opts ...Option) *analysis.Analyzer {
	cfg := &config{minBranches: 2}
	for _, o := range opts {
		o(cfg)
	}

	return &analysis.Analyzer{
		Name:             "booleanbranch",
		RunDespiteErrors: true,
		Doc:              "detects intermediate boolean variables used for branching that should be switch statements instead",
		ResultType:       reflect.TypeFor[[]*Result](),
		Requires:         []*analysis.Analyzer{filedata.Analyzer, suppress.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			return run(pass, cfg)
		},
	}
}

func run(pass *analysis.Pass, cfg *config) ([]*Result, error) {
	fd := pass.ResultOf[filedata.Analyzer].(*filedata.Data)
	var results []*Result

	for _, file := range pass.Files {
		results = append(results, analyzeFile(pass, file, fd.Content[file], cfg)...)
	}

	return results, nil
}

// boolAssign tracks a boolean comparison assignment like `x := expr == "val"`.
type boolAssign struct {
	varName    string
	sourceExpr string // text of the LHS of == or !=
	pos        token.Pos
}

// boolAssignDetail stores full detail needed for fix generation.
type boolAssignDetail struct {
	varName    string
	sourceExpr string
	cmpValue   string
	negated    bool
	assignNode *ast.AssignStmt
}

// switchCase maps a boolean variable to its switch case content.
type switchCase struct {
	cmpValue string
	body     *ast.BlockStmt
}

func analyzeFile(pass *analysis.Pass, file *ast.File, content []byte, cfg *config) []*Result {
	var results []*Result

	for _, decl := range file.Decls {
		funcDecl, ok := decl.(*ast.FuncDecl)
		if !ok || funcDecl.Body == nil {
			continue
		}

		results = append(results, analyzeFunction(pass, funcDecl, content, cfg)...)
	}

	return results
}

func analyzeFunction(pass *analysis.Pass, fn *ast.FuncDecl, content []byte, cfg *config) []*Result {
	assigns := collectBoolAssigns(pass.Fset, fn.Body, content)

	// Group by source expression.
	groups := make(map[string][]boolAssign)

	var sources []string

	for _, ba := range assigns {
		if groups[ba.sourceExpr] == nil {
			sources = append(sources, ba.sourceExpr)
		}

		groups[ba.sourceExpr] = append(groups[ba.sourceExpr], ba)
	}

	var (
		results  []*Result
		accepted []analysis.TextEdit
	)

	for _, sourceExpr := range sources {
		group := groups[sourceExpr]
		if len(group) < cfg.minBranches {
			continue
		}

		varNames := make([]string, len(group))

		varSet := make(map[string]bool, len(group))
		for i, ba := range group {
			varNames[i] = ba.varName
			varSet[ba.varName] = true
		}

		if !usedInBranching(fn.Body, varSet) || suppress.At(pass, fn.Pos()) || suppress.At(pass, group[0].pos) {
			continue
		}

		pos := pass.Fset.Position(group[0].pos)
		suggestion := fmt.Sprintf("Replace boolean variables with switch %s { ... }", sourceExpr)

		diag := analysis.Diagnostic{
			Pos:     fn.Pos(),
			End:     fn.End(),
			Message: fmt.Sprintf("boolean branching on %q should use a switch statement (%d branches)", sourceExpr, len(group)),
		}

		fix := rewrite{reason: "the source text is not available"}
		// Attempt to build SuggestedFixes using detailed assign info.
		if len(content) > 0 {
			detailedAssigns := collectDetailedAssigns(pass.Fset, fn.Body, content)

			detailedGroups := make(map[string][]boolAssignDetail)
			for _, da := range detailedAssigns {
				detailedGroups[da.sourceExpr] = append(detailedGroups[da.sourceExpr], da)
			}

			detailedGroup := detailedGroups[sourceExpr]

			detailVarSet := make(map[string]bool, len(detailedGroup))
			for _, da := range detailedGroup {
				detailVarSet[da.varName] = true
			}

			fix = buildRewrite(pass, content, sourceExpr, detailedGroup, findIfChains(fn.Body, detailVarSet), fn.Body)
		}

		if fix.reason == "" && overlap(slices.Concat(accepted, fix.edits)) {
			fix = rewrite{reason: "it overlaps another rewrite in this function; run the fixer again after applying that one"}
		}

		if fix.reason == "" {
			accepted = append(accepted, fix.edits...)
			diag.SuggestedFixes = []analysis.SuggestedFix{{
				Message:   fmt.Sprintf("Replace boolean branching on %q with switch statement", sourceExpr),
				TextEdits: fix.edits,
			}}
		}

		pass.Report(diag)

		results = append(results, &Result{
			File:             pos.Filename,
			Line:             pos.Line,
			Column:           pos.Column,
			Function:         fn.Name.Name,
			SourceVariable:   sourceExpr,
			BooleanVariables: varNames,
			BranchCount:      len(group),
			Suggestion:       suggestion,
			Reason:           fix.reason,
			booleansRemoved:  fix.removed,
			switchCases:      fix.cases,
		})
	}

	return results
}

// collectBoolAssigns finds all `v := expr == val` or `v := expr != val`
// assignments in the function body.
func collectBoolAssigns(fset *token.FileSet, body *ast.BlockStmt, content []byte) []boolAssign {
	var results []boolAssign

	ast.Inspect(body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}

		if assign.Tok != token.DEFINE && assign.Tok != token.ASSIGN {
			return true
		}

		if len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			return true
		}

		ident, ok := assign.Lhs[0].(*ast.Ident)
		if !ok {
			return true
		}

		binExpr, ok := assign.Rhs[0].(*ast.BinaryExpr)
		if !ok {
			return true
		}

		if binExpr.Op != token.EQL && binExpr.Op != token.NEQ {
			return true
		}

		src := exprText(fset, content, binExpr.X)
		results = append(results, boolAssign{
			varName:    ident.Name,
			sourceExpr: src,
			pos:        assign.Pos(),
		})

		return true
	})

	return results
}

// collectDetailedAssigns finds boolean comparison assignments throughout the
// function body, capturing the comparison value for fix generation. Detection
// has always walked nested blocks, so fix generation must see the same sites.
func collectDetailedAssigns(fset *token.FileSet, body *ast.BlockStmt, content []byte) []boolAssignDetail {
	var results []boolAssignDetail

	ast.Inspect(body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}

		if assign.Tok != token.DEFINE && assign.Tok != token.ASSIGN {
			return true
		}

		if len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			return true
		}

		ident, ok := assign.Lhs[0].(*ast.Ident)
		if !ok {
			return true
		}

		binExpr, ok := assign.Rhs[0].(*ast.BinaryExpr)
		if !ok {
			return true
		}

		if binExpr.Op != token.EQL && binExpr.Op != token.NEQ {
			return true
		}

		src := exprText(fset, content, binExpr.X)
		cmp := exprText(fset, content, binExpr.Y)

		results = append(results, boolAssignDetail{
			varName:    ident.Name,
			sourceExpr: src,
			cmpValue:   cmp,
			negated:    binExpr.Op == token.NEQ,
			assignNode: assign,
		})

		return true
	})

	return results
}

// usedInBranching checks whether any of the given variable names appear as
// conditions in if statements within the block.
func usedInBranching(body *ast.BlockStmt, varSet map[string]bool) bool {
	found := false

	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}

		ifStmt, ok := n.(*ast.IfStmt)
		if !ok {
			return true
		}

		if condUsesVar(ifStmt.Cond, varSet) {
			found = true
			return false
		}

		return true
	})

	return found
}

// condUsesVar checks if a condition expression references any variable in varSet.
func condUsesVar(expr ast.Expr, varSet map[string]bool) bool {
	if expr == nil {
		return false
	}

	switch e := expr.(type) {
	case *ast.Ident:
		return varSet[e.Name]
	case *ast.UnaryExpr:
		return condUsesVar(e.X, varSet)
	case *ast.BinaryExpr:
		return condUsesVar(e.X, varSet) || condUsesVar(e.Y, varSet)
	case *ast.ParenExpr:
		return condUsesVar(e.X, varSet)
	}

	return false
}

// findIfChains finds every root if/else-if chain that directly branches on
// one of the derived booleans. Separate if statements remain separate switches;
// this preserves intervening statements and comments.
func findIfChains(body *ast.BlockStmt, varSet map[string]bool) []*ast.IfStmt {
	children := make(map[*ast.IfStmt]bool)

	ast.Inspect(body, func(n ast.Node) bool {
		ifStmt, ok := n.(*ast.IfStmt)
		if !ok {
			return true
		}

		if condDirectlyUsesVar(ifStmt.Cond, varSet) {
			child, ok := ifStmt.Else.(*ast.IfStmt)
			if ok && condDirectlyUsesVar(child.Cond, varSet) {
				children[child] = true
			}
		}

		return true
	})

	var roots []*ast.IfStmt

	ast.Inspect(body, func(n ast.Node) bool {
		ifStmt, ok := n.(*ast.IfStmt)
		if !ok {
			return true
		}

		if condDirectlyUsesVar(ifStmt.Cond, varSet) && !children[ifStmt] {
			roots = append(roots, ifStmt)
		}

		return true
	})

	return roots
}

// condDirectlyUsesVar checks if a condition is directly a boolean variable reference.
func condDirectlyUsesVar(expr ast.Expr, varSet map[string]bool) bool {
	if expr == nil {
		return false
	}

	ident, ok := expr.(*ast.Ident)
	if !ok {
		return false
	}

	return varSet[ident.Name]
}

// extractCases walks the if/else-if chain and maps each branch to a switch case.
func extractCases(ifStmt *ast.IfStmt, varToDetail map[string]boolAssignDetail) []switchCase {
	var cases []switchCase

	current := ifStmt
	for current != nil {
		ident, ok := current.Cond.(*ast.Ident)
		if !ok {
			return nil
		}

		detail, ok := varToDetail[ident.Name]
		if !ok {
			return nil
		}

		cases = append(cases, switchCase{
			cmpValue: detail.cmpValue,
			body:     current.Body,
		})

		if current.Else == nil {
			break
		}

		switch e := current.Else.(type) {
		case *ast.IfStmt:
			current = e
		case *ast.BlockStmt:
			cases = append(cases, switchCase{
				cmpValue: "",
				body:     e,
			})
			current = nil
		default:
			current = nil
		}
	}

	return cases
}

// rewrite is the fix of one finding, or the reason there is none.
type rewrite struct {
	edits   []analysis.TextEdit
	removed []string
	cases   int
	reason  string
}

// buildRewrite creates edits for every directly supported branch. A derived
// boolean is removed only when all of its remaining uses are the conditions
// being replaced; values retained for later data flow stay intact.
func buildRewrite(pass *analysis.Pass, content []byte, sourceExpr string, assigns []boolAssignDetail, chains []*ast.IfStmt, body *ast.BlockStmt) rewrite {
	fset := pass.Fset
	details := detailsByName(assigns)
	convertedConditions := make(map[token.Pos]bool)

	var out rewrite

	for _, chain := range chains {
		cases := extractCases(chain, details)
		if len(cases) == 0 {
			continue
		}

		if srctext.SpansRawString(chain) {
			return rewrite{reason: srctext.RawStringReason}
		}

		obstacle := chainObstacle(pass.TypesInfo, body, chain, details)
		if obstacle != "" {
			return rewrite{reason: obstacle}
		}

		for current := chain; current != nil; {
			convertedConditions[current.Cond.Pos()] = true
			next, _ := current.Else.(*ast.IfStmt)
			current = next
		}

		indent := srctext.Indentation(content, fset.Position(chain.Pos()).Offset)
		out.edits = append(out.edits, analysis.TextEdit{
			Pos:     chain.Pos(),
			End:     endOfIfChain(chain),
			NewText: []byte(buildSwitchText(fset, content, sourceExpr, cases, indent)),
		})
		out.cases += len(cases)
	}

	// Refuse a partial rewrite: leaving any derived boolean in an unsupported
	// branch condition would make the detector/fixer disagreement persist.
	branchUses := 0

	ast.Inspect(body, func(n ast.Node) bool {
		ifStmt, ok := n.(*ast.IfStmt)
		if ok && condUsesVar(ifStmt.Cond, namesOf(assigns)) {
			branchUses++
		}

		return true
	})

	if branchUses != len(convertedConditions) || out.cases == 0 {
		return rewrite{reason: "a branch condition is not simply one of the booleans"}
	}

	for _, ba := range assigns {
		// Assigning to a variable declared elsewhere can be observed there.
		declared := pass.TypesInfo.Defs[ba.assignNode.Lhs[0].(*ast.Ident)] != nil
		if !declared || usedOutsideConditions(body, ba, convertedConditions) {
			continue
		}

		startOffset := fset.Position(ba.assignNode.Pos()).Offset
		endOffset := fset.Position(ba.assignNode.End()).Offset

		lineStart := bytes.LastIndexByte(content[:startOffset], '\n') + 1

		lineEnd := len(content)

		newline := bytes.IndexByte(content[endOffset:], '\n')
		if newline >= 0 {
			lineEnd = endOffset + newline + 1
		}

		before := bytes.TrimSpace(content[lineStart:startOffset])

		after := bytes.TrimSpace(content[endOffset:lineEnd])
		if len(before) > 0 || len(after) > 0 && !bytes.HasPrefix(after, []byte("//")) {
			return rewrite{reason: fmt.Sprintf("the comparison declaring %s shares its line with other code", ba.varName)}
		}

		out.edits = append(out.edits, analysis.TextEdit{
			Pos: fset.File(ba.assignNode.Pos()).Pos(lineStart),
			End: fset.File(ba.assignNode.End()).Pos(lineEnd),
		})
		out.removed = append(out.removed, ba.varName)
	}

	if overlap(out.edits) {
		return rewrite{reason: "a chain is nested in another one"}
	}

	return out
}

// overlap reports whether two of edits touch the same text.
func overlap(edits []analysis.TextEdit) bool {
	sorted := slices.SortedFunc(slices.Values(edits), func(a, b analysis.TextEdit) int { return cmp.Compare(a.Pos, b.Pos) })

	for i := 1; i < len(sorted); i++ {
		if sorted[i].Pos < sorted[i-1].End {
			return true
		}
	}

	return false
}

func detailsByName(assigns []boolAssignDetail) map[string]boolAssignDetail {
	out := make(map[string]boolAssignDetail, len(assigns))
	for _, assign := range assigns {
		out[assign.varName] = assign
	}

	return out
}

func namesOf(assigns []boolAssignDetail) map[string]bool {
	out := make(map[string]bool, len(assigns))
	for _, assign := range assigns {
		out[assign.varName] = true
	}

	return out
}

func usedOutsideConditions(body *ast.BlockStmt, assign boolAssignDetail, converted map[token.Pos]bool) bool {
	used := false

	ast.Inspect(body, func(n ast.Node) bool {
		if used {
			return false
		}

		ident, ok := n.(*ast.Ident)
		if !ok || ident.Name != assign.varName || ident.Pos() == assign.assignNode.Lhs[0].Pos() {
			return true
		}

		for condPos := range converted {
			ifStmt := findIfAt(body, condPos)
			if ifStmt != nil && ident.Pos() >= ifStmt.Cond.Pos() && ident.Pos() < ifStmt.Cond.End() {
				return true
			}
		}

		used = true

		return false
	})

	return used
}

func findIfAt(body *ast.BlockStmt, condPos token.Pos) *ast.IfStmt {
	var found *ast.IfStmt

	ast.Inspect(body, func(n ast.Node) bool {
		if found != nil {
			return false
		}

		ifStmt, ok := n.(*ast.IfStmt)
		if ok && ifStmt.Cond.Pos() == condPos {
			found = ifStmt
			return false
		}

		return true
	})

	return found
}

// endOfIfChain returns the End position of the entire if/else-if chain.
func endOfIfChain(ifStmt *ast.IfStmt) token.Pos {
	if ifStmt.Else == nil {
		return ifStmt.End()
	}

	switch e := ifStmt.Else.(type) {
	case *ast.IfStmt:
		return endOfIfChain(e)
	case *ast.BlockStmt:
		return e.End()
	}

	return ifStmt.End()
}

// buildSwitchText generates the switch statement source text.
func buildSwitchText(fset *token.FileSet, content []byte, sourceExpr string, cases []switchCase, indent string) string {
	var sb strings.Builder
	sb.WriteString("switch ")
	sb.WriteString(sourceExpr)
	sb.WriteString(" {\n")

	for _, c := range cases {
		if c.cmpValue == "" {
			sb.WriteString("default:\n")
		} else {
			sb.WriteString("case ")
			sb.WriteString(c.cmpValue)
			sb.WriteString(":\n")
		}

		bodyText := srctext.Normalize(srctext.BlockText(fset, content, c.body))
		if bodyText != "" {
			sb.WriteString(srctext.IndentLines(bodyText, "\t"))
			sb.WriteByte('\n')
		}
	}

	sb.WriteString("}")

	return srctext.ApplyIndent(sb.String(), indent)
}

// exprText extracts the source text for an expression using the file set and
// raw file content.
func exprText(fset *token.FileSet, content []byte, expr ast.Expr) string {
	if len(content) == 0 {
		return ""
	}

	start := fset.Position(expr.Pos()).Offset

	end := fset.Position(expr.End()).Offset
	if start < 0 || end < 0 || start >= len(content) || end > len(content) || start >= end {
		return ""
	}

	return string(content[start:end])
}
