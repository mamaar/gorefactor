package lsp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// patience is how long a test waits for diagnostics that must come.
const patience = 2 * time.Minute

type published struct {
	URI         string       `json:"uri"`
	Version     int          `json:"version"`
	Diagnostics []diagnostic `json:"diagnostics"`
}

// editor starts a server on root for a client that takes diagnostics.
func editor(t *testing.T, root string) *client {
	t.Helper()

	c := connect(t)
	c.initialize(t, map[string]any{
		"rootUri": uriOf(root),
		"capabilities": map[string]any{"textDocument": map[string]any{
			"publishDiagnostics": map[string]any{"versionSupport": true},
		}},
	})

	return c
}

// publishedFor reads until the server publishes diagnostics of path that ok
// accepts, and returns them. seen is called with every publication before.
// Diagnostics of a file of never fail the test.
func (c *client) publishedFor(tb testing.TB, path string, ok func(published) bool, never ...string) published {
	tb.Helper()

	stop := time.AfterFunc(patience, func() { _ = c.outW.Close() })
	defer stop.Stop()

	for {
		r := c.receive(tb)
		if r.Method != "textDocument/publishDiagnostics" {
			continue
		}

		var p published

		err := json.Unmarshal(r.Params, &p)
		if err != nil {
			tb.Fatal(err)
		}

		if len(p.Diagnostics) > 0 && slices.ContainsFunc(never, func(path string) bool { return p.URI == uriOf(path) }) {
			tb.Fatalf("published %s: %v", p.URI, lines(p.Diagnostics))
		}

		if p.URI == uriOf(path) && ok(p) {
			return p
		}
	}
}

// lines renders diagnostics as "line:character-line:character severity source: message".
func lines(diagnostics []diagnostic) []string {
	out := make([]string, len(diagnostics))
	for i, d := range diagnostics {
		out[i] = d.String()
	}

	return out
}

func mentions(texts ...string) func(published) bool {
	return func(p published) bool {
		all := strings.Join(lines(p.Diagnostics), "\n")

		return !slices.ContainsFunc(texts, func(text string) bool { return !strings.Contains(all, text) })
	}
}

func clean(p published) bool { return len(p.Diagnostics) == 0 }

func wantLines(t *testing.T, got []diagnostic, want ...string) {
	t.Helper()

	if !slices.Equal(lines(got), want) {
		t.Errorf("diagnostics:\n%s\nwant:\n%s", strings.Join(lines(got), "\n"), strings.Join(want, "\n"))
	}
}

const goModFile = "module example.com/a\n\ngo 1.24\n"

func TestServe_PublishesCompileErrorsOfUnsavedText(t *testing.T) {
	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": "package a\n"})
	path := filepath.Join(root, "a.go")
	c := editor(t, root)

	c.didOpen(t, path, "package a\n\nimport \"os\"\n\nfunc F() {\n\tx := 1\n\tvar _, _ int = len(\"𝄞é\"), \"no\"\n}\n")

	got := c.publishedFor(t, path, mentions("declared and not used"))
	wantLines(t, got.Diagnostics,
		`2:7-2:11 1 compiler: "os" imported and not used`,
		`5:1-5:2 1 compiler: declared and not used: x`,
		`6:28-6:32 1 compiler: cannot use "no" (untyped string constant) as int value in variable declaration`,
	)

	for i, unnecessary := range []bool{true, true, false} {
		if slices.Contains(got.Diagnostics[i].Tags, unnecessaryTag) != unnecessary {
			t.Errorf("%s: tags %v", got.Diagnostics[i], got.Diagnostics[i].Tags)
		}
	}

	if got.Version != 1 {
		t.Errorf("version %d, want 1", got.Version)
	}

	// What no build includes is not compiled.
	c.change(t, path, "//go:build ignore\n\npackage a\n\nvar x int = \"\"\n")
	c.publishedFor(t, path, clean)

	c.send(t, map[string]any{"method": "textDocument/didClose", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
	}})
	c.publishedFor(t, path, clean)
}

func TestServe_ASyntaxErrorIsAllThatIsSaidOfItsPackage(t *testing.T) {
	root := writeFiles(t, map[string]string{
		"go.mod": goModFile,
		"a/a.go": "package a\n\nfunc F() {}\n",
		"b/b.go": "package b\n\nimport \"example.com/a/a\"\n\nvar _ = a.F\n",
	})
	path, importer := filepath.Join(root, "a/a.go"), filepath.Join(root, "b/b.go")
	c := editor(t, root)

	c.didOpen(t, importer, "package b\n\nimport \"example.com/a/a\"\n\nvar x int = \"\"\nvar _ = a.F\n")
	c.publishedFor(t, importer, mentions("cannot use"))

	c.didOpen(t, path, "package a\n\nvar y int = \"\"\n\nfunc F( {}\n")

	got := c.publishedFor(t, path, mentions("expected"))
	for _, d := range got.Diagnostics {
		if d.Source != "syntax" || d.Severity != 1 {
			t.Errorf("unexpected %s", d)
		}
	}

	// The compiler does not check what imports a package that does not parse.
	c.publishedFor(t, importer, clean)

	// A file without a package clause is in no package, but is what is typed.
	c.change(t, path, "packag a\n")
	c.publishedFor(t, path, mentions("0:0-0:1 1 syntax: expected 'package'"))
}

func TestServe_AnEditShowsTheErrorsOfAnOpenImporter(t *testing.T) {
	const declared = "package a\n\nfunc First[E any](e []E) E { return e[0] }\n"

	root := writeFiles(t, map[string]string{
		"go.mod":      goModFile,
		"a/a.go":      declared,
		"b/b.go":      "package b\n",
		"b/b_test.go": "package b_test\n\nimport \"example.com/a/a\"\n\nvar _ int = a.First([]int{1})\n",
	})
	path, importer := filepath.Join(root, "a/a.go"), filepath.Join(root, "b/b_test.go")
	c := editor(t, root)

	c.didOpen(t, path, declared)
	c.didOpen(t, importer, "package b_test\n\nimport \"example.com/a/a\"\n\nvar _ int = a.First([]int{1})\n")

	c.change(t, path, "package a\n\nfunc First[E any](e []E) string { return \"\" }\n")

	got := c.publishedFor(t, importer, mentions("cannot use"))
	if got.Diagnostics[0].Range.Start.Line != 4 {
		t.Errorf("unexpected %s", got.Diagnostics[0])
	}

	c.change(t, path, declared)
	c.publishedFor(t, importer, clean)
}

func TestServe_DropsWhatWasFoundInOlderText(t *testing.T) {
	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": "package a\n"})
	path := filepath.Join(root, "a.go")
	c := editor(t, root)

	c.didOpen(t, path, "package a\n")
	c.change(t, path, "package a\n\nvar x int = \"\"\n")
	c.send(t, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
		"textDocument":   map[string]any{"uri": uriOf(path), "version": 3},
		"contentChanges": []map[string]any{{"text": "package a\n\nvar y string = 1\n"}},
	}})

	c.publishedFor(t, path, func(p published) bool {
		want := map[int]string{1: "", 2: "string constant", 3: "cannot use 1"}[p.Version]
		if got := strings.Join(lines(p.Diagnostics), "\n"); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("version %d: %q", p.Version, got)
		}

		return p.Version == 3
	})
}

const findings = `package a

import (
	"errors"
	"sync"
)

type locked struct{ mu sync.Mutex }

func byValue(locked) {}

var errBad = errors.New("Bad.")

var errKept = errors.New("Kept.") //nolint:errmsgstyle

//nolint:govet
func alsoByValue(locked) {}

func Unused() { byValue(locked{}); alsoByValue(locked{}); _, _ = errBad, errKept }
`

func TestServe_PublishesFindingsAndThoseOfTheModuleOnSave(t *testing.T) {
	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": findings})
	path := filepath.Join(root, "a.go")
	c := editor(t, root)

	c.didOpen(t, path, findings)

	got := c.publishedFor(t, path, mentions("errmsgstyle"))

	var rendered []string
	for _, d := range got.Diagnostics {
		rendered = append(rendered, d.Source+" "+strings.Fields(d.String())[1])
	}

	slices.Sort(rendered)

	if want := []string{"copylocks 2", "errmsgstyle 4", "errmsgstyle 4"}; !slices.Equal(rendered, want) {
		t.Errorf("got %v, want %v:\n%s", rendered, want, strings.Join(lines(got.Diagnostics), "\n"))
	}

	c.send(t, map[string]any{"method": "textDocument/didSave", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
	}})
	c.publishedFor(t, path, mentions("unusedexport", "errmsgstyle"))

	// What was found in the saved text does not hold for another.
	c.change(t, path, "\n"+findings)

	after := c.publishedFor(t, path, mentions("errmsgstyle"))
	if mentions("unusedexport")(after) {
		t.Errorf("kept a finding of older text:\n%s", strings.Join(lines(after.Diagnostics), "\n"))
	}

	// Nor does it once the module does not compile: uses go unseen there.
	c.change(t, path, findings)
	c.publishedFor(t, path, mentions("unusedexport"))

	broken := filepath.Join(root, "b/b.go")

	err := os.MkdirAll(filepath.Dir(broken), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(broken, []byte("package b\n\nvar x int = \"\"\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	c.send(t, map[string]any{"method": "textDocument/didSave", "params": map[string]any{
		"textDocument": map[string]any{"uri": uriOf(broken)},
	}})
	c.publishedFor(t, path, func(p published) bool { return mentions("errmsgstyle")(p) && !mentions("unusedexport")(p) })
}

// Without the facts of dependencies printf, lostcancel and nilness would report
// what cannot be reached.
func TestServe_ReportsNothingThatNeedsFactsOfDependencies(t *testing.T) {
	const test = `package a

import (
	"context"
	"log"
	"runtime"
	"testing"

	"example.com/dep"
)

func TestX(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var p *int
	if p == nil {
		switch {
		case testing.Short():
			log.Fatal(dep.Sprintf("%d", 1))
		case testing.Verbose():
			t.Fatal(ctx)
		default:
			runtime.Goexit()
		}
	}
	_ = *p
	cancel()
}
`

	root := writeFiles(t, map[string]string{
		"main/go.mod":    goModFile + "\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => ../dep\n",
		"main/a.go":      "package a\n",
		"main/a_test.go": test,
		"dep/go.mod":     "module example.com/dep\n\ngo 1.24\n",
		"dep/dep.go":     "package dep\n\nimport \"fmt\"\n\nfunc Sprintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }\n",
	})
	path := filepath.Join(root, "main/a_test.go")
	c := editor(t, filepath.Join(root, "main"))

	c.didOpen(t, path, test)

	r := c.ask(t, "textDocument/diagnostic", map[string]any{"textDocument": map[string]any{"uri": uriOf(path)}})
	if got := result[report](t, r); len(got.Items) != 0 {
		t.Errorf("diagnostics:\n%s", strings.Join(lines(got.Items), "\n"))
	}
}

func TestServe_AnswersAPullInANestedModule(t *testing.T) {
	const source = "package n\n\nfunc F() {\n\treturn\n\tprintln()\n}\n\nvar x int = \"\"\n"

	root := writeFiles(t, map[string]string{
		"go.mod":        goModFile,
		"a.go":          "package a\n",
		"nested/go.mod": "module example.com/n\n\ngo 1.24\n",
		"nested/n.go":   source,
		"nested/o.go":   "package n\n\nfunc G() {\n\treturn\n\tprintln()\n}\n",
	})
	c := connect(t)
	c.start(t, root)

	pull := func(name string) []diagnostic {
		r := c.ask(t, "textDocument/diagnostic", map[string]any{
			"textDocument": map[string]any{"uri": uriOf(filepath.Join(root, "nested", name))},
		})

		got := result[report](t, r)
		if got.Kind != "full" {
			t.Errorf("kind %q", got.Kind)
		}

		return got.Items
	}

	wantLines(t, pull("n.go"),
		`7:12-7:14 1 compiler: cannot use "" (untyped string constant) as int value in variable declaration`,
		`4:1-4:10 2 unreachable: unreachable code (govet unreachable)`,
	)

	c.change(t, filepath.Join(root, "nested/n.go"), strings.Replace(source, `""`, "0", 1))

	wantLines(t, pull("n.go"), `4:1-4:10 2 unreachable: unreachable code (govet unreachable)`)
	wantLines(t, pull("o.go"), `4:1-4:10 2 unreachable: unreachable code (govet unreachable)`)
}
