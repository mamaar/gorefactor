package complexity

import (
	"fmt"
	"go/ast"
	"go/token"
	"reflect"
	"sort"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"

	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// Result is the typed result returned for MCP consumption.
type Result struct {
	Function             string `json:"function"`
	File                 string `json:"file"`
	Line                 int    `json:"line"`
	CyclomaticComplexity int    `json:"cyclomatic_complexity"`
	CognitiveComplexity  int    `json:"cognitive_complexity"`
	LinesOfCode          int    `json:"lines_of_code"`
	Parameters           int    `json:"parameters"`
	MaxNestingDepth      int    `json:"max_nesting_depth"`
	Level                string `json:"level"`
}

// Metrics holds raw complexity numbers.
type Metrics struct {
	// CyclomaticComplexity is 1 plus the ifs, loops, cases other than default,
	// && and || of the function.
	CyclomaticComplexity int
	// CognitiveComplexity follows the definition by SonarSource, except that
	// recursion adds nothing.
	CognitiveComplexity int
	LinesOfCode         int
	Parameters          int
	MaxNestingDepth     int
}

type config struct {
	minComplexity int
}

// Option configures the analyzer.
type Option func(*config)

// WithMinComplexity sets the minimum cyclomatic complexity threshold.
func WithMinComplexity(n int) Option {
	return func(c *config) { c.minComplexity = n }
}

// Analyzer is the complexity analyzer with default options.
var Analyzer = NewAnalyzer()

// NewAnalyzer creates a configured complexity analyzer.
func NewAnalyzer(opts ...Option) *analysis.Analyzer {
	cfg := config{minComplexity: 10}
	for _, opt := range opts {
		opt(&cfg)
	}

	return &analysis.Analyzer{
		Name:             "complexity",
		RunDespiteErrors: true,
		Doc:              "analyzes cyclomatic and cognitive complexity of functions",
		ResultType:       reflect.TypeFor[[]*Result](),
		Run:              makeRun(cfg),
		Requires:         []*analysis.Analyzer{inspect.Analyzer, suppress.Analyzer},
	}
}

func makeRun(cfg config) func(*analysis.Pass) (any, error) {
	return func(pass *analysis.Pass) (any, error) {
		insp := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
		var results []*Result

		for cur := range insp.Root().Preorder((*ast.FuncDecl)(nil)) {
			funcDecl := cur.Node().(*ast.FuncDecl)
			if funcDecl.Body == nil {
				continue
			}

			metrics := calculateMetrics(pass.Fset, funcDecl)
			if metrics.CyclomaticComplexity < cfg.minComplexity || suppress.At(pass, funcDecl.Pos()) {
				continue
			}

			pos := pass.Fset.Position(funcDecl.Pos())
			level := classifyComplexity(metrics.CyclomaticComplexity)

			pass.Report(analysis.Diagnostic{
				Pos:     funcDecl.Pos(),
				End:     funcDecl.End(),
				Message: fmt.Sprintf("function %s has cyclomatic complexity %d (%s)", funcDecl.Name.Name, metrics.CyclomaticComplexity, level),
			})

			results = append(results, &Result{
				Function:             funcDecl.Name.Name,
				File:                 pos.Filename,
				Line:                 pos.Line,
				CyclomaticComplexity: metrics.CyclomaticComplexity,
				CognitiveComplexity:  metrics.CognitiveComplexity,
				LinesOfCode:          metrics.LinesOfCode,
				Parameters:           metrics.Parameters,
				MaxNestingDepth:      metrics.MaxNestingDepth,
				Level:                level,
			})
		}

		sort.Slice(results, func(i, j int) bool {
			return results[i].CyclomaticComplexity > results[j].CyclomaticComplexity
		})

		return results, nil
	}
}

func calculateMetrics(fset *token.FileSet, funcDecl *ast.FuncDecl) *Metrics {
	m := &Metrics{
		CyclomaticComplexity: 1,
		LinesOfCode:          fset.Position(funcDecl.Body.Rbrace).Line - fset.Position(funcDecl.Body.Lbrace).Line + 1,
		Parameters:           funcDecl.Type.Params.NumFields(),
	}

	m.add(funcDecl.Body, 0)

	return m
}

// add counts what is under n, if anything, which sits inside depth nested
// structures. Closures count as part of the function they are in.
func (m *Metrics) add(n ast.Node, depth int) {
	if n == nil {
		return
	}

	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.IfStmt:
			m.CognitiveComplexity += 1 + depth
			m.addIf(n, depth)
		case *ast.ForStmt:
			m.CyclomaticComplexity++
			m.CognitiveComplexity += 1 + depth
			m.add(n.Init, depth)
			m.add(n.Cond, depth)
			m.add(n.Post, depth)
			m.nest(n.Body, depth)
		case *ast.RangeStmt:
			m.CyclomaticComplexity++
			m.CognitiveComplexity += 1 + depth
			m.add(n.X, depth)
			m.nest(n.Body, depth)
		case *ast.SwitchStmt:
			m.CognitiveComplexity += 1 + depth
			m.add(n.Init, depth)
			m.add(n.Tag, depth)
			m.nest(n.Body, depth)
		case *ast.TypeSwitchStmt:
			m.CognitiveComplexity += 1 + depth
			m.add(n.Init, depth)
			m.add(n.Assign, depth)
			m.nest(n.Body, depth)
		case *ast.SelectStmt:
			m.CognitiveComplexity += 1 + depth
			m.nest(n.Body, depth)
		case *ast.FuncLit:
			m.nest(n.Body, depth)
		case *ast.BinaryExpr:
			if n.Op != token.LAND && n.Op != token.LOR {
				return true
			}

			m.addLogical(n, depth)
		case *ast.CaseClause:
			if n.List != nil {
				m.CyclomaticComplexity++
			}

			return true
		case *ast.CommClause:
			if n.Comm != nil {
				m.CyclomaticComplexity++
			}

			return true
		case *ast.BranchStmt:
			if n.Label != nil {
				m.CognitiveComplexity++
			}
		default:
			return true
		}

		return false
	})
}

// nest counts the body of a nested structure.
func (m *Metrics) nest(body *ast.BlockStmt, depth int) {
	m.MaxNestingDepth = max(m.MaxNestingDepth, depth+1)
	m.add(body, depth+1)
}

// addIf counts an if apart from its own cognitive weight, which depends on
// whether it follows an else.
func (m *Metrics) addIf(n *ast.IfStmt, depth int) {
	m.CyclomaticComplexity++
	m.add(n.Init, depth)
	m.add(n.Cond, depth)
	m.nest(n.Body, depth)

	if n.Else != nil {
		m.CognitiveComplexity++
	}

	switch other := n.Else.(type) {
	case *ast.IfStmt:
		m.addIf(other, depth)
	case *ast.BlockStmt:
		m.nest(other, depth)
	}
}

// addLogical counts the operators of a condition. Each run of the same one
// takes one effort to understand.
func (m *Metrics) addLogical(n *ast.BinaryExpr, depth int) {
	last := token.ILLEGAL

	var visit func(ast.Expr)

	visit = func(e ast.Expr) {
		b, ok := e.(*ast.BinaryExpr)
		if !ok || b.Op != token.LAND && b.Op != token.LOR {
			m.add(e, depth)
			return
		}

		visit(b.X)

		m.CyclomaticComplexity++

		if b.Op != last {
			m.CognitiveComplexity++
			last = b.Op
		}

		visit(b.Y)
	}

	visit(n)
}

func classifyComplexity(complexity int) string {
	switch {
	case complexity >= 20:
		return "extreme"
	case complexity >= 15:
		return "very_high"
	case complexity >= 10:
		return "high"
	case complexity >= 5:
		return "moderate"
	default:
		return "low"
	}
}
