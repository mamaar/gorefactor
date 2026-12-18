package srctext

import (
	"go/ast"
	"go/token"
	"slices"
	"strconv"
	"strings"
)

// LiteralRun is a run of neighbouring string literals in a concatenation, all
// on one line, and the one literal of the same value.
type LiteralRun struct {
	Literals []ast.Expr
	Text     string
}

// LiteralRuns returns the runs in the concatenation sum, the outermost + of it.
// literal returns the source of an operand that is a string literal, else "". A
// comment between two literals keeps them apart.
func LiteralRuns(fset *token.FileSet, content []byte, sum *ast.BinaryExpr, literal func(ast.Expr) string) []LiteralRun {
	var (
		runs []LiteralRun
		run  LiteralRun
	)

	flush := func() {
		if len(run.Literals) > 1 {
			runs = append(runs, run)
		}

		run = LiteralRun{}
	}

	for _, operand := range operandsOf(sum) {
		text := literal(operand)
		if text == "" {
			flush()
			continue
		}

		if len(run.Literals) > 0 {
			joined, ok := joinLiterals(run.Text, text)
			if ok && sameLine(fset, content, run.Literals[len(run.Literals)-1], operand) {
				run.Literals = append(run.Literals, operand)
				run.Text = joined

				continue
			}
		}

		flush()

		run = LiteralRun{Literals: []ast.Expr{operand}, Text: text}
	}

	flush()

	return runs
}

// operandsOf returns the operands of sum from left to right.
func operandsOf(sum *ast.BinaryExpr) []ast.Expr {
	operands := []ast.Expr{sum.Y}

	left, ok := sum.X.(*ast.BinaryExpr)
	for ok && left.Op == token.ADD {
		operands = append(operands, left.Y)
		sum = left
		left, ok = sum.X.(*ast.BinaryExpr)
	}

	operands = append(operands, sum.X)
	slices.Reverse(operands)

	return operands
}

// sameLine reports whether a and b are on one line with only a + between them.
func sameLine(fset *token.FileSet, content []byte, a, b ast.Expr) bool {
	file := fset.File(a.Pos())
	between := string(content[file.Offset(a.End()):file.Offset(b.Pos())])

	return file.Line(a.Pos()) == file.Line(b.End()) && strings.TrimSpace(between) == "+"
}

// joinLiterals returns the source of a literal with the value of the string
// literal a followed by that of b. It keeps their spelling where it can.
func joinLiterals(a, b string) (string, bool) {
	if a[0] == b[0] {
		return a[:len(a)-1] + b[1:], true
	}

	raw := func(s string) bool { return s[0] == '`' }

	interpreted := a
	if raw(a) {
		interpreted = b
	}

	if !strings.ContainsAny(interpreted, "\\`\r") {
		return "`" + a[1:len(a)-1] + b[1:len(b)-1] + "`", true
	}

	quoted := func(s string) (string, bool) {
		if !raw(s) {
			return s, true
		}

		value, err := strconv.Unquote(s)

		return strconv.Quote(value), err == nil
	}

	left, leftOK := quoted(a)
	right, rightOK := quoted(b)

	return left[:len(left)-1] + right[1:], leftOK && rightOK
}
