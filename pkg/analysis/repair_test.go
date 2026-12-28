package analysis

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"testing"
)

func TestParseRepairedKeepsWhatFollows(t *testing.T) {
	const tail = "\nfunc after() {}\n"

	cases := map[string]string{
		"a trailing dot":          "func f(t T) {\n\tx := t.\n}\n",
		"a dot before a keyword":  "func f(t T) {\n\tx := t.\n\treturn\n}\n",
		"an open call":            "func f(t T) {\n\tg(t,\n\th()\n}\n",
		"an open block":           "func f(t T) {\n\tif t.ok {\n\t\tg()\n}\n",
		"no closing brace":        "func f(t T) {\n\tg()\n",
		"an if without its block": "func f(t T) {\n\tif t.\n\tg()\n}\n",
		"an open composite":       "func f() {\n\tx := T{a: 1,\n}\n",
		"a raw string left open":  "func f() {\n\tx := `\n}\n",
		"a comment left open":     "func f() {\n\t/* x\n}\n",
		"an open index":           "func f() {\n\tx := m[\n\tg()\n}\n",
		"a half signature":        "func f(a int,\n",
		"a trailing operator":     "func f() {\n\tx := a +\n}\n",
		"a closer too many":       "func f() {\n\tg())\n}\n",
	}

	for name, broken := range cases {
		t.Run(name, func(t *testing.T) {
			src := []byte("package p\n\nfunc before() {}\n\n" + broken + tail)
			fset := token.NewFileSet()

			file, err := ParseRepaired(fset, "p.go", src, parser.ParseComments|parser.AllErrors)
			if err == nil {
				t.Fatal("want the parser's own error")
			}

			var found []string

			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}

				found = append(found, fn.Name.Name)

				// What is kept is where it was.
				at := fset.PositionFor(fn.Name.Pos(), false)
				if got := string(src[at.Offset : at.Offset+len(fn.Name.Name)]); got != fn.Name.Name {
					t.Errorf("%s is at %q", fn.Name.Name, got)
				}

				if end := fset.PositionFor(fn.End(), false).Offset; end > len(src) {
					t.Errorf("%s ends past the file", fn.Name.Name)
				}
			}

			for _, want := range []string{"before", "after"} {
				if !slices.Contains(found, want) {
					t.Errorf("%s is gone: %v", want, found)
				}
			}
		})
	}
}
