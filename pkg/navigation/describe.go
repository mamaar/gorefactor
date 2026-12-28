package navigation

import (
	"bytes"
	"go/ast"
	"go/constant"
	"go/doc/comment"
	"go/format"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// Declaration is how something is written in source.
type Declaration struct {
	Code  string // Go code
	Doc   string // the text of its doc comment
	Owner string // the type a field or interface method is written in
}

// DeclarationAt returns what is declared under name on the line of at, read from
// v's source: dependencies may be typed from export data, which has no
// comments. Code is set for types, constants and functions without a type check.
func DeclarationAt(v *analysis.View, at token.Position, name string) (Declaration, bool) {
	path := strings.Replace(at.Filename, "$GOROOT", runtime.GOROOT(), 1) //nolint:staticcheck // export data's own spelling

	content, err := v.ReadFile(path)
	if err != nil {
		return Declaration{}, false
	}

	fset := token.NewFileSet()

	// A file with errors still yields its declarations.
	file, _ := analysis.ParseRepaired(fset, path, content, parser.ParseComments|parser.SkipObjectResolution)
	if file == nil {
		return Declaration{}, false
	}

	f := &declarationFinder{fset: fset, content: content, name: name, line: at.Line, column: at.Column}
	ast.Inspect(file, f.visit)

	return f.found, f.matched
}

// declarationFinder looks for a name on a line, preferring the one at column:
// export data does not always carry columns.
type declarationFinder struct {
	fset         *token.FileSet
	content      []byte
	name         string
	line, column int

	gen     *ast.GenDecl
	owner   string
	found   Declaration
	matched bool
	exact   bool
}

func (f *declarationFinder) visit(node ast.Node) bool {
	switch n := node.(type) {
	case *ast.FuncDecl:
		f.match(n.Name, func() Declaration {
			return Declaration{Code: f.gofmt(f.text(n.Pos(), n.Type.End())), Doc: n.Doc.Text()}
		})
	case *ast.GenDecl:
		f.gen, f.owner = n, ""
	case *ast.TypeSpec:
		f.owner = n.Name.Name
		f.match(n.Name, func() Declaration {
			return Declaration{Code: f.gofmt("type " + f.text(n.Pos(), n.End())), Doc: f.specDoc(n.Doc, n.Comment)}
		})
	case *ast.ValueSpec:
		for i, id := range n.Names {
			f.match(id, func() Declaration { return f.value(n, i) })
		}
	case *ast.Field:
		names := n.Names
		if len(names) == 0 {
			names = embeddedName(n.Type)
		}

		for _, id := range names {
			f.match(id, func() Declaration {
				d := Declaration{Doc: n.Doc.Text(), Owner: f.owner}
				if d.Doc == "" {
					d.Doc = n.Comment.Text()
				}

				if n.Tag != nil {
					d.Code = n.Tag.Value
				}

				return d
			})
		}
	}

	return true
}

func (f *declarationFinder) match(id *ast.Ident, describe func() Declaration) {
	p := f.fset.PositionFor(id.Pos(), false)
	if id.Name != f.name || p.Line != f.line || f.exact {
		return
	}

	exact := p.Column == f.column
	if f.matched && !exact {
		return
	}

	f.found, f.matched, f.exact = describe(), true, exact
}

// value describes the i'th name of a constant or variable. Code holds the
// expression a constant is written as, if any.
func (f *declarationFinder) value(spec *ast.ValueSpec, i int) Declaration {
	d := Declaration{Doc: f.specDoc(spec.Doc, spec.Comment)}
	if i < len(spec.Values) {
		d.Code = f.text(spec.Values[i].Pos(), spec.Values[i].End())
	}

	return d
}

// specDoc is the spec's own comment, else that of its declaration, else the one
// after it.
func (f *declarationFinder) specDoc(doc, after *ast.CommentGroup) string {
	switch {
	case doc != nil:
		return doc.Text()
	case f.gen != nil && f.gen.Doc != nil:
		return f.gen.Doc.Text()
	}

	return after.Text()
}

func (f *declarationFinder) text(from, to token.Pos) string {
	file := f.fset.File(from)

	// Offset takes the end of an unfinished node, past the file, for its end.
	return string(f.content[file.Offset(from):file.Offset(to)])
}

// gofmt formats the declaration code, or returns it as it is when it does not parse.
func (f *declarationFinder) gofmt(code string) string {
	out, err := format.Source([]byte(code))
	if err != nil {
		return code
	}

	return string(out)
}

// embeddedName returns the identifier an embedded field of type t is named by.
func embeddedName(t ast.Expr) []*ast.Ident {
	switch t := t.(type) {
	case *ast.Ident:
		return []*ast.Ident{t}
	case *ast.SelectorExpr:
		return []*ast.Ident{t.Sel}
	case *ast.StarExpr:
		return embeddedName(t.X)
	case *ast.IndexExpr:
		return embeddedName(t.X)
	case *ast.IndexListExpr:
		return embeddedName(t.X)
	}

	return nil
}

// Describe returns how obj is declared, with other packages' names qualified by
// q. obj was checked in v and is not declared by the language or package unsafe.
func Describe(v *analysis.View, obj gotypes.Object, q gotypes.Qualifier) Declaration {
	var src Declaration

	if obj.Pos().IsValid() {
		// Without the source there is still the type to show.
		src, _ = DeclarationAt(v, v.Workspace.FileSet.PositionFor(obj.Pos(), false), obj.Name())
	}

	d := Declaration{Doc: src.Doc, Owner: src.Owner}

	switch obj := obj.(type) {
	case *gotypes.Func:
		d.Code = funcCode(obj, q)
	case *gotypes.Var:
		if obj.IsField() {
			d.Code = "field " + obj.Name() + " " + gotypes.TypeString(obj.Type(), q)
			if src.Code != "" {
				d.Code += " " + src.Code // the tag
			}

			break
		}

		d.Code = "var " + qualified(obj, q) + " " + gotypes.TypeString(obj.Type(), q)
	case *gotypes.Const:
		d.Code = constCode(obj, src.Code, q)
	case *gotypes.TypeName:
		param, ok := obj.Type().(*gotypes.TypeParam)

		switch {
		case ok:
			d.Code = "type parameter " + obj.Name() + " " + gotypes.TypeString(param.Constraint(), q)
		case src.Code != "":
			d.Code = src.Code
		default:
			d.Code = "type " + obj.Name() + " " + gotypes.TypeString(obj.Type().Underlying(), q)
		}
	case *gotypes.Label:
		d.Code = "label " + obj.Name()
	default:
		d.Code = gotypes.ObjectString(obj, q)
	}

	return d
}

// qualified is obj's name, with its package's if it is another one's.
func qualified(obj gotypes.Object, q gotypes.Qualifier) string {
	if obj.Pkg() == nil || obj.Parent() != obj.Pkg().Scope() {
		return obj.Name()
	}

	pkg := q(obj.Pkg())
	if pkg == "" {
		return obj.Name()
	}

	return pkg + "." + obj.Name()
}

func funcCode(fn *gotypes.Func, q gotypes.Qualifier) string {
	var b bytes.Buffer

	b.WriteString("func ")

	sig := fn.Signature()

	recv := sig.Recv()
	if recv != nil {
		b.WriteString("(")

		_, iface := recv.Type().Underlying().(*gotypes.Interface)
		if !iface && recv.Name() != "" {
			b.WriteString(recv.Name() + " ")
		}

		gotypes.WriteType(&b, recv.Type(), q)
		b.WriteString(") ")
		b.WriteString(fn.Name())
	} else {
		b.WriteString(qualified(fn, q))
	}

	b.WriteString(signatureCode(sig, q))

	return b.String()
}

// signatureCode is what follows the name of a function of type sig.
func signatureCode(sig *gotypes.Signature, q gotypes.Qualifier) string {
	var b bytes.Buffer

	gotypes.WriteSignature(&b, sig, q)

	return b.String()
}

// constCode shows the expression a constant is written as, and its value when
// that reads differently.
func constCode(c *gotypes.Const, expr string, q gotypes.Qualifier) string {
	value := c.Val().String() // shortens long strings
	if c.Val().Kind() == constant.Int {
		value = c.Val().ExactString()
	}

	// A string is shown as its value alone when written as a literal, or over lines.
	_, err := strconv.Unquote(expr)
	if c.Val().Kind() == constant.String && (err == nil || strings.Contains(expr, "\n")) {
		expr = ""
	}

	nanoseconds, exact := constant.Int64Val(constant.ToInt(c.Val()))
	if exact && isDuration(c.Type()) {
		value = time.Duration(nanoseconds).String()
	}

	code := "const " + qualified(c, q) + " " + gotypes.TypeString(c.Type(), q) + " = "

	switch expr {
	case "", value, c.Val().ExactString():
		return code + value
	}

	return code + expr + " // " + value
}

func isDuration(t gotypes.Type) bool {
	named, ok := t.(*gotypes.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "time" && named.Obj().Name() == "Duration"
}

// A line that would open a fence of tildes, which DocMarkdown's printer lets through.
var tildeFence = regexp.MustCompile(`(?m)^( *(?:- |\d+\. )?)~~~`)

// DocMarkdown renders the text of a doc comment as Markdown. Nothing in it can
// open a block that goes on past it.
func DocMarkdown(doc string) string {
	var p comment.Parser

	pr := comment.Printer{DocLinkBaseURL: "https://pkg.go.dev", HeadingLevel: 3, HeadingID: func(*comment.Heading) string { return "" }}

	return tildeFence.ReplaceAllString(string(pr.Markdown(p.Parse(doc))), `$1\~~~`)
}
