package lsp

import (
	"encoding/json"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// TestRandomRepairs removes random functions and methods from the code below
// REFACTOR_ROOT, as unsaved text, and compiles what each repair offered where
// they were used leaves.
func TestRandomRepairs(t *testing.T) {
	source := os.Getenv("REFACTOR_ROOT")
	if source == "" {
		t.Skip("set REFACTOR_ROOT to the module to repair")
	}

	seed, _ := strconv.ParseUint(os.Getenv("REFACTOR_SEED"), 10, 64)
	wanted, _ := strconv.Atoi(os.Getenv("REFACTOR_N"))
	root, mirror := copySources(t, source), copySources(t, source)
	victims := victimsOf(t, root)
	random := rand.New(rand.NewPCG(seed, 1))
	random.Shuffle(len(victims), func(i, j int) { victims[i], victims[j] = victims[j], victims[i] })

	c := generateClient(t, root)
	offered, accepted, refusedCount := map[string]int{}, map[string]int{}, map[string]int{}
	reasons := map[string]int{}
	tried, broken, version := 0, 0, 1

	for _, v := range victims {
		if tried == wanted {
			break
		}

		original, err := os.ReadFile(v.path)
		if err != nil {
			t.Fatal(err)
		}

		without := string(original[:v.from]) + string(original[v.to:])
		rel, _ := filepath.Rel(root, v.path)
		to := filepath.Join(mirror, rel)

		err = os.WriteFile(to, []byte(without), 0o644)
		if err != nil {
			t.Fatal(err)
		}

		before := compileErrors(t, mirror, rel)
		// The first place that names what is gone.
		at, path, ok := namedByError(before, v.name, mirror)

		if ok {
			tried++
			version++

			path = filepath.Join(root, path)
			text := []byte(without)

			if path != v.path {
				text, err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
			}

			c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
				"textDocument": map[string]any{"uri": uriOf(v.path), "languageId": "go", "version": version, "text": without},
			}})

			line := strings.Split(string(text), "\n")[at.Line-1]
			start := position{Line: at.Line - 1, Character: utf16Encoding.position([]byte(line), at.Column-1).Character}

			for _, a := range refactorActionsAt(t, c, path, span{start, start}, quickFix) {
				if a.Data == nil {
					continue // an analyzer's fix
				}

				offered[a.Kind]++

				r := c.resolve(t, a)

				if r.Error != nil {
					refusedCount[a.Kind]++
					reasons[shortReason(r.Error.Message)]++

					continue
				}

				accepted[a.Kind]++

				var resolved codeAction

				err := json.Unmarshal(r.Result, &resolved)
				if err != nil {
					t.Fatal(err)
				}

				why := stillBroken(t, root, mirror, resolved, rel, before)
				if why != "" {
					broken++

					t.Errorf("BROKEN %s without %s of %s:\n%s", a.Title, v.name, rel, why)
				}
			}

			c.send(t, map[string]any{"method": "textDocument/didClose", "params": map[string]any{
				"textDocument": map[string]any{"uri": uriOf(v.path)},
			}})
		}

		err = os.WriteFile(to, original, 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}

	t.Logf("%d removals: offered %v, accepted %v, refused %v, %d broken", tried, offered, accepted, refusedCount, broken)

	for reason, n := range reasons {
		t.Logf("    %d x %s", n, reason)
	}
}

type victim struct {
	path, name string
	from, to   int
}

// victimsOf returns the functions and methods of the files that are no tests.
func victimsOf(t *testing.T, root string) []victim {
	t.Helper()

	var files []string

	for _, s := range randomSites(t, root)[sourceAddTest] {
		if !strings.HasSuffix(s.path, "_test.go") {
			files = append(files, s.path)
		}
	}

	slices.Sort(files)

	var out []victim

	for _, path := range slices.Compact(files) {
		fset := token.NewFileSet()

		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}

		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if ok {
				out = append(out, victim{path, fn.Name.Name, fset.Position(fn.Pos()).Offset, fset.Position(fn.End()).Offset})
			}
		}
	}

	return out
}

// compileErrors returns those of the packages of the folder of the file rel.
func compileErrors(t *testing.T, root, rel string) []packages.Error {
	t.Helper()

	loaded, err := packages.Load(&packages.Config{
		Mode: packages.NeedName | packages.NeedSyntax | packages.NeedTypes | packages.NeedImports, Dir: root, Tests: true,
	}, "./"+filepath.ToSlash(filepath.Dir(rel)))
	if err != nil {
		t.Fatal(err)
	}

	var out []packages.Error

	for _, p := range loaded {
		out = append(out, p.Errors...)
	}

	return out
}

// namedByError returns where the first error about the missing name is, and its
// file below root.
func namedByError(found []packages.Error, name, root string) (at token.Position, path string, ok bool) {
	for _, e := range found {
		if !strings.HasSuffix(e.Msg, "undefined: "+name) && !strings.Contains(e.Msg, "."+name+" undefined") &&
			!strings.Contains(e.Msg, "missing method "+name+")") {
			continue
		}

		parts := strings.Split(e.Pos, ":")
		if len(parts) != 3 {
			continue
		}

		line, _ := strconv.Atoi(parts[1])
		column, _ := strconv.Atoi(parts[2])

		rel, err := filepath.Rel(root, parts[0])
		if err == nil {
			return token.Position{Line: line, Column: column}, rel, true
		}
	}

	return at, "", false
}

// stillBroken applies resolved to mirror, where the file rel lacks what was
// removed, and returns the errors that are new, or that nothing got better.
func stillBroken(t *testing.T, root, mirror string, resolved codeAction, rel string, before []packages.Error) string {
	t.Helper()

	restore := map[string]string{}

	for _, d := range resolved.Edit.DocumentChanges {
		path, err := pathOf(d.TextDocument.URI)
		if err != nil {
			t.Fatal(err)
		}

		name, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}

		to := filepath.Join(mirror, name)

		content, err := os.ReadFile(to)
		if err != nil {
			t.Fatal(err)
		}

		restore[to] = string(content)

		err = os.WriteFile(to, []byte(edited(t, utf16Encoding, string(content), d.Edits)), 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}

	after := compileErrors(t, mirror, rel)

	for to, content := range restore {
		err := os.WriteFile(to, []byte(content), 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}

	known := map[string]bool{}
	for _, e := range before {
		known[e.Msg] = true
	}

	var added []string

	for _, e := range after {
		// go list quotes the first type errors again, which change as others go.
		if e.Kind == packages.ListError && strings.HasPrefix(e.Msg, "# ") {
			continue
		}

		// What only the removed body imported is reported once nothing else is wrong.
		if !known[e.Msg] && !strings.Contains(e.Msg, "imported and not used") {
			added = append(added, e.Error())
		}
	}

	if len(added) > 0 || len(after) >= len(before) {
		return strconv.Itoa(len(before)) + " errors before, " + strconv.Itoa(len(after)) + " after\n" + strings.Join(added, "\n")
	}

	return ""
}

// TestRandomStubs asserts that random types of the code below REFACTOR_ROOT
// implement random interfaces of the standard library, as unsaved text, and
// compiles what stubbing the missing methods leaves.
func TestRandomStubs(t *testing.T) {
	source := os.Getenv("REFACTOR_ROOT")
	if source == "" {
		t.Skip("set REFACTOR_ROOT to the module to repair")
	}

	seed, _ := strconv.ParseUint(os.Getenv("REFACTOR_SEED"), 10, 64)
	wanted, _ := strconv.Atoi(os.Getenv("REFACTOR_N"))
	root, mirror := copySources(t, source), copySources(t, source)
	random := rand.New(rand.NewPCG(seed, 1))
	interfaces := [][2]string{
		{"io", "Reader"}, {"io", "ReadWriteCloser"}, {"fmt", "Stringer"}, {"fmt", "Formatter"}, {"context", "Context"},
		{"sort", "Interface"}, {"net/http", "Handler"}, {"encoding/json", "Marshaler"}, {"container/heap", "Interface"},
		{"go/ast", "Node"}, {"go/types", "Importer"}, {"", "error"},
	}

	var sites []struct{ path, name string }

	for _, s := range randomSites(t, root)["refactor.extract.interface"] {
		fset := token.NewFileSet()

		file, err := parser.ParseFile(fset, s.path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}

		for _, d := range file.Decls {
			gen, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}

			for _, spec := range gen.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if ok && ts.TypeParams == nil && !ts.Assign.IsValid() && fset.Position(ts.Name.Pos()).Line == s.within.Start.Line+1 {
					sites = append(sites, struct{ path, name string }{s.path, ts.Name.Name})
				}
			}
		}
	}

	slices.SortFunc(sites, func(a, b struct{ path, name string }) int { return strings.Compare(a.path+a.name, b.path+b.name) })
	random.Shuffle(len(sites), func(i, j int) { sites[i], sites[j] = sites[j], sites[i] })

	c := generateClient(t, root)
	offered, accepted, broken := 0, 0, 0
	reasons := map[string]int{}

	for version, v := range sites {
		if offered == wanted {
			break
		}

		// compileErrors says nothing of a file the build leaves out.
		if built, err := build.Default.MatchFile(filepath.Dir(v.path), filepath.Base(v.path)); err != nil || !built {
			continue
		}

		original, err := os.ReadFile(v.path)
		if err != nil {
			t.Fatal(err)
		}

		of := interfaces[random.IntN(len(interfaces))]
		name := of[1]
		text := string(original)

		if of[0] != "" {
			name = "asserted." + name
			head, rest, _ := strings.Cut(text, "\npackage ")

			if rest == "" {
				head, rest = "", strings.TrimPrefix(text, "package ")
			}

			clause, body, _ := strings.Cut(rest, "\n")
			text = head + "\npackage " + clause + "\n\nimport asserted \"" + of[0] + "\"\n" + body
		}

		text += "\nvar _ " + name + " = (*" + v.name + ")(nil)\n"
		rel, _ := filepath.Rel(root, v.path)
		to := filepath.Join(mirror, rel)

		err = os.WriteFile(to, []byte(text), 0o644)
		if err != nil {
			t.Fatal(err)
		}

		before := compileErrors(t, mirror, rel)

		c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
			"textDocument": map[string]any{"uri": uriOf(v.path), "languageId": "go", "version": version + 1, "text": text},
		}})

		at := utf16Encoding.position([]byte(text), strings.LastIndex(text, "(*"))

		for _, a := range refactorActionsAt(t, c, v.path, span{at, at}, "quickfix.stubMethods") {
			if a.Data == nil {
				continue
			}

			offered++

			r := c.ask(t, "codeAction/resolve", a)
			for r.Method != "" {
				r = c.receive(t)
			}

			if r.Error != nil {
				reasons[shortReason(r.Error.Message)]++
				continue
			}

			accepted++

			var resolved codeAction

			err := json.Unmarshal(r.Result, &resolved)
			if err != nil {
				t.Fatal(err)
			}

			why := stillBroken(t, root, mirror, resolved, rel, before)
			if why != "" {
				broken++

				t.Errorf("BROKEN %s in %s:\n%s", a.Title, rel, why)
			}
		}

		c.send(t, map[string]any{"method": "textDocument/didClose", "params": map[string]any{
			"textDocument": map[string]any{"uri": uriOf(v.path)},
		}})

		err = os.WriteFile(to, original, 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}

	t.Logf("stubs: %d offered, %d accepted, %d broken", offered, accepted, broken)

	for reason, n := range reasons {
		t.Logf("    %d x %s", n, reason)
	}
}
