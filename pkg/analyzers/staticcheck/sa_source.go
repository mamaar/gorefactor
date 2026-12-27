package staticcheck

import (
	"go/ast"
	"go/build/constraint"
	"go/token"
	"go/types"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// The SA checks of build lines, directives, tags and declarations.
var (
	SA4019 = newCheck("SA4019", "build constraints given twice", repeatedConstraint)
	SA5008 = newCheck("SA5008", "struct tags that encoding/json and encoding/xml cannot use", structTags)
	SA9004 = newCheck("SA9004", "constant groups where only the first has a type", untypedConstants)
	SA9009 = newCheck("SA9009", "compiler directives that a space makes plain comments", spacedDirective)
)

func repeatedConstraint(pass *analysis.Pass, n ast.Node) {
	file, ok := n.(*ast.File)
	if !ok {
		return
	}

	seen := make(map[string]bool)

	for _, group := range file.Comments {
		if group.Pos() >= file.Package {
			break
		}

		for _, c := range group.List {
			if !constraint.IsPlusBuild(c.Text) {
				continue
			}

			terms := strings.Fields(c.Text[strings.Index(c.Text, "+build")+len("+build"):])
			slices.Sort(terms)

			line := strings.Join(terms, " ")
			if seen[line] {
				pass.Reportf(file.Package, "identical build constraints %q and %q", line, line)
			}

			seen[line] = true
		}
	}
}

func structTags(pass *analysis.Pass, n ast.Node) {
	s, ok := n.(*ast.StructType)
	if !ok {
		return
	}

	for _, field := range s.Fields.List {
		if field.Tag == nil {
			continue
		}

		value, err := strconv.Unquote(field.Tag.Value)
		if err != nil {
			continue
		}

		tag := reflect.StructTag(value)
		// encoding/json and its tests try what they refuse.
		if json, ok := tag.Lookup("json"); ok && !strings.HasPrefix(pass.Pkg.Path(), "encoding/json") {
			jsonTag(pass, field, json)
		}

		if xml, ok := tag.Lookup("xml"); ok {
			if problem := xmlTag(field, xml); problem != "" {
				pass.Reportf(field.Tag.Pos(), "invalid XML tag: %s", problem)
			}
		}
	}
}

// quotable reports whether encoding/json can put a value of t in a string.
func quotable(t types.Type) bool {
	if ptr, ok := t.Underlying().(*types.Pointer); ok {
		t = ptr.Elem()
	}

	if _, ok := types.Unalias(t).(*types.TypeParam); ok {
		return true
	}

	basic, ok := t.Underlying().(*types.Basic)

	return ok && basic.Info()&(types.IsBoolean|types.IsInteger|types.IsFloat|types.IsString) != 0
}

func jsonTag(pass *analysis.Pass, field *ast.Field, tag string) {
	if tag == "-" {
		return
	}

	seen := make(map[string]bool)

	for i, option := range strings.Split(tag, ",") {
		// The first is the name.
		if i == 0 || option == "" {
			continue
		}

		switch {
		case seen[option]:
			pass.Reportf(field.Tag.Pos(), "duplicate JSON option %q", option)
		case option == "string":
			if !quotable(pass.TypesInfo.TypeOf(field.Type)) {
				pass.Reportf(field.Tag.Pos(), "the JSON string option only applies to fields of type string, floating point, integer or bool")
			}
		case option == "omitempty", option == "omitzero", option == "inline", option == "unknown", option == "embed",
			option == "nocase", option == "strictcase", strings.HasPrefix(option, "case:"), strings.HasPrefix(option, "format:"):
		default:
			pass.Reportf(field.Tag.Pos(), "unknown JSON option %q", option)
		}

		seen[option] = true
	}
}

// xmlTag returns why encoding/xml refuses the tag, else "".
func xmlTag(field *ast.Field, tag string) string {
	if tag == "-" {
		return ""
	}

	name, options, _ := strings.Cut(tag, ",")
	if _, after, spaced := strings.Cut(name, " "); spaced {
		name = after
	}

	modes := make(map[string]bool)
	omitempty := false

	for option := range strings.SplitSeq(options, ",") {
		switch option {
		case "attr", "cdata", "chardata", "innerxml", "comment", "any":
			modes[option] = true
		case "omitempty":
			omitempty = true
		case "":
		default:
			return "unknown option " + strconv.Quote(option)
		}
	}

	xmlName := len(field.Names) == 1 && field.Names[0].Name == "XMLName"
	anyAttr := len(modes) == 2 && modes["any"] && modes["attr"]
	element := len(modes) == 0 || len(modes) == 1 && modes["any"]

	switch {
	case xmlName && options != "":
		return "cannot use options on the XMLName field"
	case len(modes) > 1 && !anyAttr:
		return "options that exclude each other"
	case !element && !modes["attr"] && name != "":
		return "this option takes no name"
	case omitempty && !element && !modes["attr"]:
		return "omitempty only applies to elements and attributes"
	case !element && strings.Contains(name, ">"):
		return "a>b chain only applies to elements"
	}

	return ""
}

// untypedConstants reports a run of constants, on lines that follow each other,
// where the first has a type and the others are literals that do not get it.
func untypedConstants(pass *analysis.Pass, n ast.Node) {
	decl, ok := n.(*ast.GenDecl)
	if !ok || decl.Tok != token.CONST {
		return
	}

	var run []*ast.ValueSpec

	check := func() {
		if len(run) > 1 && typedThenLiterals(run) {
			pass.Reportf(run[0].Pos(), "only the first constant in this group has an explicit type")
		}
	}
	line := func(pos token.Pos) int { return pass.Fset.PositionFor(pos, false).Line }

	for _, spec := range decl.Specs {
		value := spec.(*ast.ValueSpec)

		if len(run) > 0 && line(value.Pos()) > line(run[len(run)-1].End())+1 {
			check()

			run = nil
		}

		run = append(run, value)
	}

	check()
}

// typedThenLiterals reports whether only the first of run has a type, and all
// are set to one kind of literal.
func typedThenLiterals(run []*ast.ValueSpec) bool {
	var kind token.Token

	for i, spec := range run {
		if (spec.Type != nil) != (i == 0) || len(spec.Names) != 1 || len(spec.Values) != 1 {
			return false
		}

		value := spec.Values[0]
		if negated, isNegated := value.(*ast.UnaryExpr); isNegated && negated.Op == token.SUB {
			value = negated.X
		}

		lit, ok := value.(*ast.BasicLit)
		if !ok || i > 0 && lit.Kind != kind {
			return false
		}

		kind = lit.Kind
	}

	return true
}

var spaced = regexp.MustCompile(`^//[ \t]+go:([a-z_]+)(.*)$`)

// isDirective reports whether what follows "go:name" reads as the directive's
// arguments, not as prose about it.
func isDirective(name, rest string) bool {
	arguments, _, _ := strings.Cut(rest, "//")

	switch name {
	case "noinline", "noescape", "nosplit", "norace", "nocheckptr", "uintptrescapes", "nowritebarrier", "registerparams":
		return strings.TrimSpace(arguments) == ""
	case "build":
		_, err := constraint.Parse("//go:build" + arguments)

		return err == nil
	case "linkname":
		n := len(strings.Fields(arguments))

		return n == 1 || n == 2
	case "generate", "embed":
		return strings.TrimSpace(arguments) != ""
	}

	return false
}

func spacedDirective(pass *analysis.Pass, n ast.Node) {
	file, ok := n.(*ast.File)
	if !ok {
		return
	}

	for _, group := range file.Comments {
		for _, c := range group.List {
			m := spaced.FindStringSubmatch(c.Text)
			if m != nil && pass.Fset.PositionFor(c.Pos(), false).Column == 1 && isDirective(m[1], m[2]) {
				pass.Reportf(c.Pos(), "ineffectual compiler directive due to extraneous space: %q", c.Text)
			}
		}
	}
}
