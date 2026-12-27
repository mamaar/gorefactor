package a

import (
	htmltemplate "html/template"
	"text/template"
)

func f(t *template.Template) {
	template.New("").Parse("{{.Name}} {{.LastName}") // want `template`
	htmltemplate.New("").Parse("{{")                 // want `template`
	template.New("x").Parse("{{ . | nope }}")
	template.New("x").Delims("<<", ">>").Parse("{{")
	template.New("x").Parse("{{ if . }}yes{{ end }}")
	// What delimiters t has is not visible here.
	t.Parse("{{")
}
