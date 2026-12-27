// Package errorwrap provides a go/analysis analyzer that detects improper error
// wrapping patterns: bare error returns, fmt.Errorf with %v instead of %w, and
// fmt.Errorf calls with no descriptive context message.
package errorwrap

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/filedata"
	"github.com/mamaar/gorefactor/pkg/analyzers/stmtfacts"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// Severity controls which violations are reported.
type Severity string

const (
	SeverityCritical Severity = "critical"
	SeverityWarning  Severity = "warning"
	SeverityInfo     Severity = "info"
)

// Violation type constants.
const (
	BareReturn  = "bare_return"
	FormatVerbV = "format_verb_v_instead_of_w"
	NoContext   = "no_context"
)

// Result is the typed result returned for MCP consumption.
type Result struct {
	File              string `json:"file"`
	Line              int    `json:"line"`
	Column            int    `json:"column"`
	Function          string `json:"function_name"`
	ViolationType     string `json:"violation_type"`
	CurrentCode       string `json:"current_code"`
	ContextSuggestion string `json:"context_suggestion"`
	Severity          string `json:"severity"`

	// Skipped marks a violation the fixer leaves alone, for SkipReason.
	Skipped    bool   `json:"skipped,omitempty"`
	SkipReason string `json:"skip_reason,omitempty"`
	// NeedsFmtImport is set when the fix writes fmt.Errorf into a file that
	// does not import fmt.
	NeedsFmtImport bool `json:"-"`
}

const (
	skipExcluded = "excluded"
	skipCaller   = "a caller already adds this context"
)

// Option configures the analyzer.
type Option func(*config)

type config struct {
	severity          Severity
	excluded          []string
	excludedSites     []string
	contextFromCaller []string
}

// WithExcludedFunctions leaves violations inside the named functions, and the
// function literals within them, unfixed. Names are Func or Type.Method.
func WithExcludedFunctions(names ...string) Option {
	return func(c *config) {
		c.excluded = names
	}
}

// WithExcludedSites leaves the violations at these places, given as file:line
// the way Result reports them, unfixed.
func WithExcludedSites(sites ...string) Option {
	return func(c *config) {
		c.excludedSites = sites
	}
}

// WithContextFromCallers leaves bare returns unfixed in the functions with
// these full names (see ContextFromCallers), in addition to those the package's
// own files give.
func WithContextFromCallers(names ...string) Option {
	return func(c *config) {
		c.contextFromCaller = names
	}
}

// WithSeverity returns an Option that sets the minimum severity level to report.
func WithSeverity(s Severity) Option {
	return func(c *config) {
		c.severity = s
	}
}

// Analyzer is the default error wrapping analyzer using SeverityCritical.
var Analyzer = NewAnalyzer()

// NewAnalyzer creates a configured *analysis.Analyzer. Without options the
// severity defaults to SeverityCritical.
func NewAnalyzer(opts ...Option) *analysis.Analyzer {
	cfg := &config{severity: SeverityCritical}
	for _, o := range opts {
		o(cfg)
	}

	return &analysis.Analyzer{
		Name:             "errorwrap",
		RunDespiteErrors: true,
		Doc:              "detects improper error wrapping: bare returns, %v instead of %w, and no descriptive context",
		Run:              makeRun(cfg),
		Requires:         []*analysis.Analyzer{filedata.Analyzer, suppress.Analyzer},
		ResultType:       reflect.TypeFor[[]*Result](),
	}
}

func makeRun(cfg *config) func(*analysis.Pass) (any, error) {
	return func(pass *analysis.Pass) (any, error) {
		fd := pass.ResultOf[filedata.Analyzer].(*filedata.Data)
		fromCallers := append(ContextFromCallers(pass.TypesInfo, pass.Files), cfg.contextFromCaller...)

		var results []*Result

		for _, file := range pass.Files {
			fmtSkip, needsFmt := fmtAvailability(pass, file)

			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || !returnsError(fn) {
					continue
				}

				site := siteInfo{
					content: fd.Content[file], fn: fn, context: declContext(pass.Pkg, fn),
					fmtSkip: fmtSkip, needsFmt: needsFmt,
				}

				obj, _ := pass.TypesInfo.Defs[fn.Name].(*types.Func)
				switch {
				case slices.Contains(cfg.excluded, qualifiedName(fn)):
					site.skip = skipExcluded
				case obj != nil && slices.Contains(fromCallers, obj.FullName()):
					site.callerSkip = skipCaller
				}

				results = append(results, analyzeFunc(pass, cfg, site)...)
			}
		}

		return results, nil
	}
}

func analyzeFunc(pass *analysis.Pass, cfg *config, site siteInfo) []*Result {
	var results []*Result
	var stack []ast.Node

	ast.Inspect(site.fn, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}

		stack = append(stack, n)

		ret, ok := n.(*ast.ReturnStmt)
		if ok {
			site.stack = stack
			results = append(results, checkReturnStmt(pass, cfg, site, ret)...)
		}

		return true
	})

	return results
}

func returnsError(fn *ast.FuncDecl) bool {
	if fn.Type.Results == nil {
		return false
	}

	for _, field := range fn.Type.Results.List {
		ident, ok := field.Type.(*ast.Ident)
		if ok && ident.Name == "error" {
			return true
		}
	}

	return false
}

// siteInfo is what the checks need to know about the function they are in.
type siteInfo struct {
	content    []byte
	fn         *ast.FuncDecl
	context    string     // what the function's errors are wrapped with
	skip       string     // why no context is added in this function
	callerSkip string     // why bare returns of this function are left alone
	siteSkip   string     // why this site gets no fix at all
	fmtSkip    string     // why fmt.Errorf cannot be written in this file
	needsFmt   bool       // the file does not import fmt
	stack      []ast.Node // ancestors of the return being checked, outermost first
}

// qualifiedName returns Func or Type.Method for a declaration.
func qualifiedName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}

	t := fn.Recv.List[0].Type
	for {
		switch x := t.(type) {
		case *ast.StarExpr:
			t = x.X
			continue
		case *ast.IndexExpr:
			t = x.X
			continue
		case *ast.IndexListExpr:
			t = x.X
			continue
		case *ast.ParenExpr:
			t = x.X
			continue
		}

		break
	}

	id, ok := t.(*ast.Ident)
	if ok {
		return id.Name + "." + fn.Name.Name
	}

	return fn.Name.Name
}

// fmtAvailability reports why fmt.Errorf cannot be written in file (another
// package is named fmt there), and whether the file lacks the fmt import.
func fmtAvailability(pass *analysis.Pass, file *ast.File) (skip string, needsImport bool) {
	if pass.Pkg.Scope().Lookup("fmt") != nil {
		return "the package declares an identifier named fmt", false
	}

	for _, imp := range file.Imports {
		importPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}

		name := path.Base(importPath)
		if imp.Name != nil {
			name = imp.Name.Name
		}

		if importPath == "fmt" && name == "fmt" {
			return "", false
		}

		if name == "fmt" {
			return "the file imports " + importPath + " under the name fmt", false
		}
	}

	return "", true
}

func checkReturnStmt(pass *analysis.Pass, cfg *config, site siteInfo, ret *ast.ReturnStmt) []*Result {
	var results []*Result

	pos := pass.Fset.Position(ret.Pos())
	if slices.Contains(cfg.excludedSites, fmt.Sprintf("%s:%d", pos.Filename, pos.Line)) {
		site.siteSkip = skipExcluded
	}

	for _, expr := range ret.Results {
		r := checkBareReturn(pass, cfg, site, ret, expr)
		if r != nil {
			results = append(results, r)
		}

		r = checkFmtErrorf(pass, cfg, site, ret, expr)
		if r != nil {
			results = append(results, r)
		}
	}

	return results
}

func checkBareReturn(pass *analysis.Pass, cfg *config, site siteInfo, ret *ast.ReturnStmt, expr ast.Expr) *Result {
	content, funcName := site.content, site.fn.Name.Name

	ident, ok := expr.(*ast.Ident)
	if !ok || !isErrorVarName(ident.Name) {
		return nil
	}

	if !matchesSeverity(cfg.severity, SeverityCritical) || !stmtfacts.ProvablyNonNil(site.stack, ret, ident.Name) {
		return nil
	}

	if getsContextElsewhere(pass, site, ident.Name) || suppress.At(pass, ret.Pos()) {
		return nil
	}

	pos := pass.Fset.Position(ret.Pos())
	code := sourceText(pass.Fset, content, ret.Pos(), ret.End())
	ctx := site.context

	// Build the suggested fix: replace the bare ident with fmt.Errorf(...)
	identStart := pass.Fset.Position(ident.Pos()).Offset
	identEnd := pass.Fset.Position(ident.End()).Offset

	var fixes []analysis.SuggestedFix

	if identStart >= 0 && identEnd > identStart && identEnd <= len(content) {
		newText := `fmt.Errorf("` + ctx + `: %w", ` + ident.Name + `)`
		fixes = append(fixes, analysis.SuggestedFix{
			Message: "Wrap bare error return with context",
			TextEdits: []analysis.TextEdit{
				{
					Pos:     ident.Pos(),
					End:     ident.End(),
					NewText: []byte(newText),
				},
			},
		})
	}

	skip := cmp.Or(site.siteSkip, site.skip, site.callerSkip, site.fmtSkip)
	if skip != "" {
		fixes = nil
	}

	pass.Report(analysis.Diagnostic{
		Pos:            ret.Pos(),
		End:            ret.End(),
		Message:        "bare error return without wrapping: use fmt.Errorf(\"" + ctx + ": %w\", " + ident.Name + ")",
		SuggestedFixes: fixes,
	})

	return &Result{
		File:              pos.Filename,
		Line:              pos.Line,
		Column:            pos.Column,
		Function:          funcName,
		ViolationType:     BareReturn,
		CurrentCode:       strings.TrimSpace(code),
		ContextSuggestion: ctx,
		Severity:          string(SeverityCritical),
		Skipped:           skip != "",
		SkipReason:        skip,
		NeedsFmtImport:    skip == "" && site.needsFmt,
	}
}

// getsContextElsewhere reports whether the error name holds already passes
// through a wrap with the function's context: it comes from a recursive call, or
// the return is in a func literal passed to a call, whose own error the function
// returns.
func getsContextElsewhere(pass *analysis.Pass, site siteInfo, name string) bool {
	for i, n := range slices.Backward(site.stack) {
		_, isLiteral := n.(*ast.FuncLit)
		if isLiteral {
			_, passed := site.stack[i-1].(*ast.CallExpr)
			return passed
		}
	}

	callee := staticCallee(pass.TypesInfo, originCall(site.stack, name))

	return callee != nil && callee == pass.TypesInfo.Defs[site.fn.Name]
}

func checkFmtErrorf(pass *analysis.Pass, cfg *config, site siteInfo, ret *ast.ReturnStmt, expr ast.Expr) *Result {
	content, funcName := site.content, site.fn.Name.Name

	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return nil
	}

	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}

	pkgIdent, ok := sel.X.(*ast.Ident)
	if !ok || pkgIdent.Name != "fmt" || sel.Sel.Name != "Errorf" {
		return nil
	}

	if len(call.Args) < 2 {
		return nil
	}

	formatLit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || formatLit.Kind != token.STRING {
		return nil
	}

	formatStr := formatLit.Value

	pos := pass.Fset.Position(ret.Pos())
	code := sourceText(pass.Fset, content, ret.Pos(), ret.End())
	ctx := site.context

	// Check for %v instead of %w
	if strings.Contains(formatStr, "%v") && !strings.Contains(formatStr, "%w") {
		lastArg := call.Args[len(call.Args)-1]

		ident, ok := lastArg.(*ast.Ident)
		if ok && isErrorVarName(ident.Name) && matchesSeverity(cfg.severity, SeverityCritical) && !suppress.At(pass, ret.Pos()) {
			litStart := pass.Fset.Position(formatLit.Pos()).Offset
			litEnd := pass.Fset.Position(formatLit.End()).Offset

			var fixes []analysis.SuggestedFix

			if litStart >= 0 && litEnd > litStart && litEnd <= len(content) {
				oldLit := string(content[litStart:litEnd])
				newLit := strings.Replace(oldLit, "%v", "%w", 1)
				fixes = append(fixes, analysis.SuggestedFix{
					Message: "Replace %v with %w in error format string",
					TextEdits: []analysis.TextEdit{
						{
							Pos:     formatLit.Pos(),
							End:     formatLit.End(),
							NewText: []byte(newLit),
						},
					},
				})
			}

			if site.siteSkip != "" {
				fixes = nil
			}

			pass.Report(analysis.Diagnostic{
				Pos:            ret.Pos(),
				End:            ret.End(),
				Message:        "use %w instead of %v to allow error unwrapping",
				SuggestedFixes: fixes,
			})

			return &Result{
				File:              pos.Filename,
				Line:              pos.Line,
				Column:            pos.Column,
				Function:          funcName,
				ViolationType:     FormatVerbV,
				CurrentCode:       strings.TrimSpace(code),
				ContextSuggestion: ctx,
				Severity:          string(SeverityCritical),
				Skipped:           site.siteSkip != "",
				SkipReason:        site.siteSkip,
			}
		}
	}

	// Check for %w with no descriptive context
	if strings.Contains(formatStr, "%w") {
		inner := strings.Trim(formatStr, `"`)
		inner = strings.Replace(inner, "%w", "", 1)
		inner = strings.TrimSpace(inner)
		inner = strings.TrimRight(inner, ": ")

		if isGenericMessage(inner) && matchesSeverity(cfg.severity, SeverityWarning) && !suppress.At(pass, ret.Pos()) {
			litStart := pass.Fset.Position(formatLit.Pos()).Offset
			litEnd := pass.Fset.Position(formatLit.End()).Offset

			var fixes []analysis.SuggestedFix

			if litStart >= 0 && litEnd > litStart && litEnd <= len(content) {
				newLit := `"` + ctx + `: %w"`
				fixes = append(fixes, analysis.SuggestedFix{
					Message: "Replace generic error message with descriptive context",
					TextEdits: []analysis.TextEdit{
						{
							Pos:     formatLit.Pos(),
							End:     formatLit.End(),
							NewText: []byte(newLit),
						},
					},
				})
			}

			skip := cmp.Or(site.siteSkip, site.skip)
			if skip != "" {
				fixes = nil
			}

			pass.Report(analysis.Diagnostic{
				Pos:            ret.Pos(),
				End:            ret.End(),
				Message:        "error message lacks descriptive context: use \"" + ctx + ": %w\"",
				SuggestedFixes: fixes,
			})

			return &Result{
				File:              pos.Filename,
				Line:              pos.Line,
				Column:            pos.Column,
				Function:          funcName,
				ViolationType:     NoContext,
				CurrentCode:       strings.TrimSpace(code),
				ContextSuggestion: ctx,
				Severity:          string(SeverityWarning),
				Skipped:           skip != "",
				SkipReason:        skip,
			}
		}
	}

	return nil
}

// matchesSeverity returns true if the violation severity meets or exceeds the
// configured threshold.
//
//	threshold: critical → only critical passes
//	threshold: warning  → critical and warning pass
//	threshold: info     → all pass
func matchesSeverity(threshold, violation Severity) bool {
	switch threshold {
	case SeverityCritical:
		return violation == SeverityCritical
	case SeverityWarning:
		return violation == SeverityCritical || violation == SeverityWarning
	case SeverityInfo:
		return true
	}

	return true
}

func sourceText(fset *token.FileSet, content []byte, from, to token.Pos) string {
	if len(content) == 0 {
		return ""
	}

	start := fset.Position(from).Offset

	end := fset.Position(to).Offset
	if start < 0 || end < 0 || start >= len(content) || end > len(content) || start >= end {
		return ""
	}

	return string(content[start:end])
}

func isErrorVarName(name string) bool {
	if name == "err" {
		return true
	}

	lower := strings.ToLower(name)

	return strings.HasSuffix(lower, "err") ||
		strings.HasSuffix(lower, "error") ||
		strings.HasPrefix(lower, "err")
}

func isGenericMessage(msg string) bool {
	lower := strings.ToLower(msg)
	generic := []string{
		"", "error", "err", "failed", "failure", "fail",
		"something went wrong", "unexpected error",
	}

	return slices.Contains(generic, lower)
}
