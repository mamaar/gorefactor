package navigation

import (
	gotypes "go/types"
	"strconv"
	"strings"
)

// qualifier names packages as the file does.
func (c *checked) qualifier() gotypes.Qualifier {
	return func(p *gotypes.Package) string {
		if p == c.pkg {
			return ""
		}

		for _, spec := range c.file.Imports {
			if spec.Name == nil || spec.Name.Name == "_" || strings.Trim(spec.Path.Value, "`\"") != p.Path() {
				continue
			}

			if spec.Name.Name == "." {
				return ""
			}

			return spec.Name.Name
		}

		return p.Name()
	}
}

func (c *checked) typeString(t gotypes.Type) string {
	switch t.(type) {
	case *gotypes.Struct:
		return "struct{...}"
	case *gotypes.Interface:
		return "interface{...}"
	}

	return gotypes.TypeString(t, c.qualifier())
}

// describe returns what is shown of obj.
func (c *checked) describe(obj gotypes.Object) Completion {
	out := Completion{Label: obj.Name(), Declared: c.docPlace(obj)}

	switch obj := obj.(type) {
	case *gotypes.Const:
		out.Kind, out.Detail = ConstantCompletion, c.typeString(obj.Type())
	case *gotypes.Var:
		out.Kind, out.Detail = VariableCompletion, c.typeString(obj.Type())
		if obj.IsField() {
			out.Kind = FieldCompletion
		}
	case *gotypes.Func:
		out.Kind, out.Detail = FunctionCompletion, c.typeString(obj.Type())
		if obj.Signature().Recv() != nil {
			out.Kind = MethodCompletion
		}
	case *gotypes.TypeName:
		out.Kind = TypeCompletion

		switch u := obj.Type().Underlying().(type) {
		case *gotypes.Struct:
			out.Kind, out.Detail = StructCompletion, "struct{...}"
		case *gotypes.Interface:
			out.Kind, out.Detail = InterfaceCompletion, "interface{...}"
		default:
			out.Detail = c.typeString(u)
		}
	case *gotypes.PkgName:
		out.Kind, out.Detail = PackageCompletion, strconv.Quote(obj.Imported().Path())
		out.Declared = nil
	case *gotypes.Builtin:
		out.Kind = FunctionCompletion
	case *gotypes.Nil:
		out.Kind = VariableCompletion
	}

	return out
}

// docPlace returns where obj is declared, or nil where nothing documents it.
func (c *checked) docPlace(obj gotypes.Object) *DocPlace {
	if obj.Pkg() == nil || !obj.Pos().IsValid() {
		return nil
	}

	at := c.fset.PositionFor(obj.Pos(), false)
	// The file asked about goes with the request, with the marker in it.
	if at.Filename == "" || at.Filename == c.path {
		return nil
	}

	return &DocPlace{Path: at.Filename, Line: at.Line, Column: at.Column, Name: obj.Name()}
}

// callable gives the completion of a function its parentheses, as a snippet,
// unless some follow or none are wanted.
func (c *checked) callable(out *Completion, obj gotypes.Object, expected expectation) {
	switch obj.(type) {
	case *gotypes.Func, *gotypes.Builtin:
	default:
		return
	}

	rest := strings.TrimLeft(string(c.content[c.end:]), " \t")
	if strings.HasPrefix(rest, "(") || strings.HasPrefix(rest, "[") {
		return
	}

	// A function wanted as a value is not called.
	if expected.want != nil {
		_, ok := expected.want.Underlying().(*gotypes.Signature)
		if ok {
			return
		}
	}

	var params []string

	sig, ok := obj.Type().(*gotypes.Signature)
	if ok {
		for v := range sig.Params().Variables() {
			params = append(params, v.Name())
		}
	}

	out.Snippet = callSnippet(obj.Name(), params, !ok)
}

// callSnippet is a call of name with a placeholder for each of params.
func callSnippet(name string, params []string, open bool) string {
	holders := make([]string, len(params))
	for i, p := range params {
		if p == "" || p == "_" {
			p = "_"
		}

		holders[i] = "${" + strconv.Itoa(i+1) + ":" + escaped(p) + "}"
	}

	inside := strings.Join(holders, ", ")
	if open {
		inside = "$0"
	}

	return name + "(" + inside + ")"
}

// escaped is text as a snippet writes it.
func escaped(text string) string {
	return strings.NewReplacer(`\`, `\\`, `$`, `\$`, `}`, `\}`).Replace(text)
}
