package lsp

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// comparedRenames is how many renames the comparison with gopls makes.
const comparedRenames = 50

// declarationsByKind returns the places of files that declare a name, by kind.
func declarationsByKind(t *testing.T, root string, files map[string]string) map[string][]comparedPlace {
	t.Helper()

	out := map[string][]comparedPlace{}

	for _, path := range slices.Sorted(maps.Keys(files)) {
		content := []byte(files[path])
		fset := token.NewFileSet()

		file, err := parser.ParseFile(fset, path, content, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}

		add := func(kind string, pos token.Pos, name string) {
			if name == "_" || name == "main" || name == "init" || strings.HasPrefix(name, "Test") {
				return
			}

			p := utf16Encoding.position(content, fset.File(pos).Offset(pos))
			rel, _ := filepath.Rel(root, path)
			out[kind] = append(out[kind], comparedPlace{
				name: rel + ":" + token.Position{Line: p.Line + 1, Column: p.Character + 1}.String(), identifier: name, params: at(path, p.Line, p.Character),
			})
		}

		fields := func(kind string, list *ast.FieldList) {
			if list == nil {
				return
			}

			for _, f := range list.List {
				for _, name := range f.Names {
					add(kind, name.Pos(), name.Name)
				}
			}
		}

		if !strings.HasSuffix(file.Name.Name, "_test") {
			add("package", file.Name.Pos(), file.Name.Name)
		}

		for _, spec := range file.Imports {
			if spec.Name != nil {
				add("import name", spec.Name.Pos(), spec.Name.Name)
			}
		}

		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					add("func", d.Name.Pos(), d.Name.Name)
				} else {
					add("method", d.Name.Pos(), d.Name.Name)
				}

				fields("receiver", d.Recv)
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						add("type", s.Name.Pos(), s.Name.Name)
					case *ast.ValueSpec:
						for _, name := range s.Names {
							add("value", name.Pos(), name.Name)
						}
					}
				}
			}
		}

		named := map[ast.Expr]bool{}

		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.StructType:
				if named[n] {
					fields("field", n.Fields)
				} else {
					fields("unnamed field", n.Fields)
				}
			case *ast.InterfaceType:
				fields("method", n.Methods)
			case *ast.FuncType:
				fields("type parameter", n.TypeParams)
				fields("parameter", n.Params)
				fields("result", n.Results)
			case *ast.TypeSpec:
				named[n.Type] = true

				fields("type parameter", n.TypeParams)
			case *ast.LabeledStmt:
				add("label", n.Label.Pos(), n.Label.Name)
			case *ast.AssignStmt:
				if n.Tok != token.DEFINE {
					return true
				}

				for _, lhs := range n.Lhs {
					id, ok := lhs.(*ast.Ident)
					if ok && id.Obj == nil {
						add("local", id.Pos(), id.Name)
					}
				}
			}

			return true
		})
	}

	return out
}

// chosen takes comparedRenames places, as many of each kind as there are and alike,
// spread over each kind's.
func chosen(byKind map[string][]comparedPlace) (kinds []string, places []comparedPlace) {
	count := map[string]int{}

	for total := 0; total < comparedRenames; {
		before := total

		for _, kind := range slices.Sorted(maps.Keys(byKind)) {
			if total < comparedRenames && count[kind] < len(byKind[kind]) {
				count[kind]++
				total++
			}
		}

		if total == before {
			break
		}
	}

	for _, kind := range slices.Sorted(maps.Keys(count)) {
		for i := range count[kind] {
			kinds = append(kinds, kind)
			places = append(places, byKind[kind][(2*i+1)*len(byKind[kind])/(2*count[kind])])
		}
	}

	return kinds, places
}

// code is src without its comments and layout.
func code(src string) string {
	var (
		s   scanner.Scanner
		out []string
	)

	fset := token.NewFileSet()
	s.Init(fset.AddFile("", fset.Base(), len(src)), []byte(src), nil, 0)

	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			return strings.Join(out, " ")
		}

		if lit == "" || tok == token.SEMICOLON {
			lit = tok.String()
		}

		out = append(out, lit)
	}
}

// outcome is what a rename makes of the files, or why it is refused.
func outcome(t *testing.T, files map[string]string, r reply) (texts map[string]string, refusal string) {
	t.Helper()

	if r.Error != nil {
		return nil, r.Error.Message
	}

	// gopls answers documentChanges whatever the client says it takes.
	var edit workspaceEdit

	err := json.Unmarshal(r.Result, &edit)
	if err != nil {
		t.Fatal(err)
	}

	changes := map[string][]textEdit{}
	maps.Copy(changes, edit.Changes)

	for _, d := range edit.DocumentChanges {
		if d.TextDocument.URI == "" {
			continue // a file operation, as gopls moves the directory of a package
		}

		changes[d.TextDocument.URI] = d.Edits
	}

	texts = map[string]string{}

	for uri, edits := range changes {
		path, err := pathOf(uri)
		if err != nil {
			t.Fatal(err)
		}

		text, ok := files[path]
		if !ok {
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			text = string(content)
		}

		slices.SortFunc(edits, func(a, b textEdit) int {
			if a.Range.Start.Line != b.Range.Start.Line {
				return a.Range.Start.Line - b.Range.Start.Line
			}

			return a.Range.Start.Character - b.Range.Start.Character
		})
		texts[path] = edited(t, utf16Encoding, text, edits)
	}

	return texts, ""
}

// differing lists the lines in which the code or, failing that, the text differ.
func differing(t *testing.T, root string, files, ours, theirs map[string]string) (inCode, inComments []string) {
	t.Helper()

	all := maps.Clone(ours)
	maps.Copy(all, theirs)

	for _, path := range slices.Sorted(maps.Keys(all)) {
		original, ok := files[path]
		if !ok {
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			original = string(content)
		}

		a, b := original, original
		if text, ok := ours[path]; ok {
			a = text
		}

		if text, ok := theirs[path]; ok {
			b = text
		}

		if a == b {
			continue
		}

		rel, _ := filepath.Rel(root, path)
		al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")

		line := rel + ": the number of lines"

		if len(al) == len(bl) {
			for i := range al {
				if al[i] != bl[i] {
					line = rel + ":" + token.Position{Line: i + 1}.String() + " ours " + strings.TrimSpace(al[i]) + " | gopls " + strings.TrimSpace(bl[i])
					if code(al[i]) != code(bl[i]) {
						break
					}
				}
			}
		}

		if code(a) == code(b) {
			inComments = append(inComments, line)
		} else {
			inCode = append(inCode, line)
		}
	}

	return inCode, inComments
}

func TestCompareRenameWithGopls(t *testing.T) {
	gopls := os.Getenv("GOPLS_PATH")
	if gopls == "" {
		t.Skip("GOPLS_PATH is not set")
	}

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	files, _ := identifiers(t, root)

	// The compared folders declare no type parameters and no labels.
	for _, name := range []string{"pkg/mutation/run.go", "pkg/mutation/gorefactormut/mut.go", "pkg/refactor/change_signature.go"} {
		content, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}

		files[filepath.Join(root, name)] = string(content)
	}

	kinds, places := chosen(declarationsByKind(t, root, files))

	ours, theirs := startOurs(t), startGopls(t, gopls, root)
	for _, p := range []*peer{ours, theirs} {
		p.initialize(t, root)
		p.open(files)
	}

	var same, comments, receivers, structs int

	for i, p := range places {
		// Every other one from a use of the name.
		if i%2 == 1 && kinds[i] != "package" {
			p = aUseOf(t, ours, p)
		}

		p.params = maps.Clone(p.params)
		p.params["newName"] = p.identifier + "Renamed"

		start := time.Now()
		a := <-ours.send("textDocument/rename", p.params)
		took := time.Since(start).Round(time.Millisecond)
		b := <-theirs.send("textDocument/rename", p.params)

		ourTexts, ourRefusal := outcome(t, files, a)
		theirTexts, theirRefusal := outcome(t, files, b)

		t.Logf("%s %s %s: %d files, %v", kinds[i], p.name, p.identifier, len(ourTexts), took)

		switch {
		case ourRefusal != "" || theirRefusal != "":
			if ourRefusal != "" && theirRefusal != "" {
				t.Logf("  both refuse\n  ours:  %s\n  gopls: %s", ourRefusal, theirRefusal)

				same++
			} else {
				t.Errorf("%s %s %s: one refuses\n  ours:  %s\n  gopls: %s", kinds[i], p.name, p.identifier, ourRefusal, theirRefusal)
			}
		default:
			// gopls moves the directory of a renamed package, and so rewrites
			// the paths that import it. The server renames no files.
			if kinds[i] == "package" {
				for path, text := range theirTexts {
					theirTexts[path] = strings.ReplaceAll(text, "/"+p.identifier+`Renamed"`, "/"+p.identifier+`"`)
				}
			}

			inCode, inComments := differing(t, root, files, ourTexts, theirTexts)
			switch {
			// gopls renames the receiver of the type's other methods with it.
			case kinds[i] == "receiver" && len(inCode) > 0 && partOf(t, files, ourTexts, theirTexts):
				receivers++

			// gopls leaves behind the identical unnamed structs that values pass
			// between, which then do not compile.
			case kinds[i] == "unnamed field" && len(inCode) > 0 && partOf(t, files, theirTexts, ourTexts):
				structs++

			case len(inCode) > 0:
				t.Errorf("%s %s %s: code differs\n  %s", kinds[i], p.name, p.identifier, strings.Join(inCode, "\n  "))
			case len(inComments) > 0:
				comments++
			default:
				same++
			}
		}
	}

	t.Logf("%d renames: %d alike, %d alike but for comments, which gopls rewrites too, %d receivers, "+
		"of which gopls renames those of the type's other methods too, %d unnamed structs, of which gopls leaves some behind",
		len(places), same, comments, receivers, structs)
}

// partOf reports whether every line ours changes, theirs changes the same way.
func partOf(t *testing.T, files, ours, theirs map[string]string) bool {
	t.Helper()

	for path, text := range ours {
		original, ok := files[path]
		if !ok {
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			original = string(content)
		}

		was, is, other := strings.Split(original, "\n"), strings.Split(text, "\n"), strings.Split(theirs[path], "\n")
		if len(is) != len(was) || len(other) != len(was) {
			return false
		}

		for i := range was {
			if is[i] != was[i] && code(is[i]) != code(other[i]) {
				return false
			}
		}
	}

	return true
}

// aUseOf returns place moved to a use of what it declares, if there is one.
func aUseOf(t *testing.T, p *peer, place comparedPlace) comparedPlace {
	t.Helper()

	params := maps.Clone(place.params)
	params["context"] = map[string]any{"includeDeclaration": false}

	r := <-p.send("textDocument/references", params)

	var found []location

	err := json.Unmarshal(r.Result, &found)
	if err != nil || len(found) == 0 {
		return place
	}

	use := found[len(found)/2]

	path, err := pathOf(use.URI)
	if err != nil {
		t.Fatal(err)
	}

	place.name += " (at a use)"
	place.params = at(path, use.Range.Start.Line, use.Range.Start.Character)

	return place
}
