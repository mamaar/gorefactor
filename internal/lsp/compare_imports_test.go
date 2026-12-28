package lsp

import (
	"encoding/json"
	"go/format"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// lone matches a block of one import, which gopls writes without parentheses:
// a block that lost all it held keeps them here.
var lone = regexp.MustCompile(`import \(\n\t("[^"]*")\n\)`)

// organizeVariant is a text of a file that both servers are asked about.
type organizeVariant struct{ name, text string }

// variantsOf returns content as it is, with each of its imports taken out, with
// one that nothing uses and with its indentation gone.
func variantsOf(t *testing.T, path, content string) []organizeVariant {
	t.Helper()

	fset := token.NewFileSet()

	file, err := parser.ParseFile(fset, path, content, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}

	out := []organizeVariant{{"as it is", content}, {"unindented", strings.ReplaceAll(content, "\n\t", "\n")}}

	for _, spec := range file.Imports {
		line := fset.Position(spec.Pos()).Line - 1
		lines := strings.SplitAfter(content, "\n")
		out = append(out, organizeVariant{"without " + spec.Path.Value, strings.Join(slices.Delete(lines, line, line+1), "")})
	}

	at := fset.Position(file.Name.End()).Offset

	return append(out, organizeVariant{"with one unused", content[:at] + "\n\nimport \"container/ring\"" + content[at:]})
}

func TestCompareWithGoplsImports(t *testing.T) {
	gopls := os.Getenv("GOPLS_PATH")
	if gopls == "" {
		t.Skip("GOPLS_PATH is not set")
	}

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	paths, err := filepath.Glob(filepath.Join(root, "pkg", "types", "*.go"))
	if err != nil {
		t.Fatal(err)
	}

	files := make(map[string]string)

	for _, path := range paths {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		files[path] = string(content)
	}

	ours, theirs := startOurs(t), startGopls(t, gopls, root)
	for _, p := range []*peer{ours, theirs} {
		p.initialize(t, root)
		p.open(files)
	}

	var (
		restored int
		times    []time.Duration
		places   int
		unused   = regexp.MustCompile(`^with one unused$`)
	)

	version := 1

	r := <-theirs.send("textDocument/rangeFormatting", map[string]any{
		"textDocument": map[string]any{"uri": uriOf(paths[0])},
		"options":      map[string]any{"tabSize": 4, "insertSpaces": false},
		"range":        span{End: position{Line: 3}},
	})
	t.Logf("range formatting by gopls: %s %v", r.Result, r.Error)

	for _, path := range slices.Sorted(maps.Keys(files)) {
		for _, v := range variantsOf(t, path, files[path]) {
			version++

			for _, p := range []*peer{ours, theirs} {
				p.write(map[string]any{"jsonrpc": "2.0", "method": "textDocument/didChange", "params": map[string]any{
					"textDocument":   map[string]any{"uri": uriOf(path), "version": version},
					"contentChanges": []map[string]any{{"text": v.text}},
				}})
			}

			name := filepath.Base(path) + " " + v.name
			places++

			for _, method := range []string{"textDocument/formatting", "textDocument/codeAction"} {
				params := map[string]any{
					"textDocument": map[string]any{"uri": uriOf(path)},
					"options":      map[string]any{"tabSize": 4, "insertSpaces": false},
					"range":        span{},
					"context":      map[string]any{"diagnostics": []any{}, "only": []string{organizeImports}},
				}

				start := time.Now()
				a := <-ours.send(method, params)

				if method == "textDocument/codeAction" {
					times = append(times, time.Since(start))
				}

				b := <-theirs.send(method, params)

				got, want := textAfter(t, a, path, v.text), textAfter(t, b, path, v.text)
				// gopls formats the lines around the imports, which formatting on
				// save does here.
				switch {
				case gofmted(got) == gofmted(want), gofmted(lone.ReplaceAllString(got, "import $1")) == gofmted(want):
				// gopls takes an alias from another file only for names that
				// file also selects from it.
				case got == files[path] && want == v.text:
					restored++
				default:
					t.Errorf("%s, %s\n ours:\n%s\n gopls:\n%s", name, method, head(got), head(want))
				}

				if method == "textDocument/codeAction" && unused.MatchString(v.name) && got == v.text {
					t.Errorf("%s: the unused import stays", name)
				}
			}
		}
	}

	t.Logf("%d imports restored that gopls leaves missing", restored)
	judgeTimes(t, places, times)
}

// A save waits for organizing. A busy machine slows single answers far past
// their usual time, so the median and the 95th percentile are held to bounds
// and the slowest answer is only reported.
const (
	organizeMedian = 50 * time.Millisecond
	organizeSlow   = 200 * time.Millisecond
)

func judgeTimes(t *testing.T, places int, times []time.Duration) {
	t.Helper()

	first, rest := times[0], slices.Sorted(slices.Values(times[1:]))
	median, p95, most := rest[len(rest)/2], rest[len(rest)*95/100], rest[len(rest)-1]

	t.Logf("%d texts; organizing took %v the first time, then median %v, 95th percentile %v, at most %v", places, first, median, p95, most)

	if median > organizeMedian || p95 > organizeSlow {
		t.Errorf("organizing took a median of %v and a 95th percentile of %v, want at most %v and %v", median, p95, organizeMedian, organizeSlow)
	}
}

func gofmted(text string) string {
	out, err := format.Source([]byte(text))
	if err != nil {
		return text
	}

	return string(out)
}

// head is the lines of text that hold its imports.
func head(text string) string {
	lines := strings.SplitAfter(text, "\n")
	return strconv.Quote(strings.Join(lines[:min(len(lines), 16)], ""))
}

// textAfter is text once the edits of r, those of formatting or of a code
// action on the file at path, are made.
func textAfter(t *testing.T, r reply, path, text string) string {
	t.Helper()

	if r.Error != nil {
		t.Fatal(r.Error)
	}

	if string(r.Result) == "null" {
		return text
	}

	var actions []struct {
		Kind string        `json:"kind"`
		Edit workspaceEdit `json:"edit"`
	}

	var edits []textEdit

	err := json.Unmarshal(r.Result, &actions)
	if err == nil && len(actions) > 0 && actions[0].Kind != "" {
		edit := actions[0].Edit

		edits = edit.Changes[uriOf(path)]
		for _, d := range edit.DocumentChanges {
			edits = append(edits, d.Edits...)
		}
	} else {
		err = json.Unmarshal(r.Result, &edits)
		if err != nil {
			t.Fatalf("%v: %s", err, r.Result)
		}
	}

	return edited(t, utf16Encoding, text, edits)
}
