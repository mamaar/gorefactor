package lsp

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// prefixes returns every nth name used in the files of dir that nothing is
// selected with, cut after letters of them.
func prefixes(t *testing.T, dir string, nth, letters int) []deletion {
	t.Helper()

	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}

	var out []deletion

	count := 0

	for _, path := range paths {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		fset := token.NewFileSet()

		file, err := parser.ParseFile(fset, path, content, 0)
		if err != nil {
			t.Fatal(err)
		}

		selected := make(map[*ast.Ident]bool)

		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if ok {
				selected[sel.Sel] = true
			}

			id, ok := n.(*ast.Ident)
			// A use of something declared elsewhere in the file or outside it.
			if !ok || selected[id] || utf8.RuneCountInString(id.Name) < 4 || id == file.Name ||
				id.Obj != nil && id.Obj.Pos() == id.Pos() {
				return true
			}

			count++
			if count%nth != 0 {
				return true
			}

			from, to := fset.Position(id.Pos()).Offset, fset.Position(id.End()).Offset
			text := string(content[:from]) + id.Name[:letters] + string(content[to:])
			out = append(out, deletion{
				path: path, name: id.Name, place: filepath.Base(path) + ":" + fset.Position(id.Pos()).String()[len(path)+1:],
				text: text, at: utf16Encoding.position([]byte(text), from+letters),
			})

			return true
		})
	}

	return out
}

// offered returns the labels of a completion result in the order a client
// shows them, without those that reach into members.
func offered(t *testing.T, r reply) (labels []string, incomplete bool) {
	t.Helper()

	if r.Error != nil || string(r.Result) == "null" {
		return nil, false
	}

	var list completed

	err := json.Unmarshal(r.Result, &list)
	if err != nil {
		t.Fatal(err)
	}

	slices.SortStableFunc(list.Items, func(a, b completedItem) int { return strings.Compare(a.SortText, b.SortText) })

	for _, l := range list.labels() {
		if !strings.ContainsAny(l, ".(") {
			labels = append(labels, l)
		}
	}

	return labels, list.Incomplete
}

func TestCompareWithGoplsCompletion(t *testing.T) {
	gopls := os.Getenv("GOPLS_PATH")
	if gopls == "" {
		t.Skip("GOPLS_PATH is not set")
	}

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(root, "pkg", "refactor")
	sample, files := deletions(t, dir, 100)

	ours, theirs := startOurs(t), startGopls(t, gopls, root)
	for _, p := range []*peer{ours, theirs} {
		p.initialize(t, root)
		p.open(files)
	}

	version := 1

	for _, kind := range []struct {
		name   string
		places []deletion
	}{{"deleted after a dot", sample}, {"two letters of a name", prefixes(t, dir, 40, 2)}, {"nothing typed of a name", prefixes(t, dir, 200, 0)}} {
		var first, five, times [2]int

		var spent [2]time.Duration

		missing, extra := make(map[string]int), make(map[string]int)
		different := 0

		for _, d := range kind.places {
			var labels [2][]string

			var cut [2]bool

			for i, p := range []*peer{ours, theirs} {
				change := func(text string) {
					p.write(map[string]any{"jsonrpc": "2.0", "method": "textDocument/didChange", "params": map[string]any{
						"textDocument":   map[string]any{"uri": uriOf(d.path), "version": version},
						"contentChanges": []map[string]any{{"text": text}},
					}})
				}

				version++

				change(d.text)

				start := time.Now()
				labels[i], cut[i] = offered(t, <-p.send("textDocument/completion", map[string]any{
					"textDocument": map[string]any{"uri": uriOf(d.path)}, "position": d.at,
				}))
				spent[i] += time.Since(start)

				version++

				change(files[d.path])

				at := slices.Index(labels[i], d.name)
				if at == 0 {
					first[i]++
				}

				if at >= 0 && at < 5 {
					five[i]++
				}

				if at >= 0 {
					times[i]++
				}
			}

			us, them := slices.Index(labels[0], d.name), slices.Index(labels[1], d.name)
			if us < 0 && them >= 0 && os.Getenv("COMPARE_ALL") != "" {
				t.Logf("UNLISTED %s %s: gopls at %d, we %q", d.place, d.name, them, head5(labels[0]))
			}

			if (us >= 0 && us < 5) != (them >= 0 && them < 5) {
				different++

				if os.Getenv("COMPARE_ALL") != "" {
					t.Logf("%s %s: ours at %d %q, gopls at %d %q", d.place, d.name, us, head5(labels[0]), them, head5(labels[1]))
				}
			}

			// gopls calls every list incomplete; ours is held against its when
			// nothing was cut from ours.
			if cut[0] {
				continue
			}

			for _, l := range labels[1] {
				if !slices.Contains(labels[0], l) {
					missing[l]++
				}
			}

			for _, l := range labels[0] {
				if !slices.Contains(labels[1], l) {
					extra[l]++
				}
			}
		}

		n := len(kind.places)
		for i, who := range []string{"ours", "gopls"} {
			t.Logf("%s, %s: %d places, listed %d, in the first five %d, first %d, %v each",
				kind.name, who, n, times[i], five[i], first[i], spent[i]/time.Duration(n))
		}

		t.Logf("%s: in the first five of one only at %d places", kind.name, different)

		for _, m := range []struct {
			what  string
			names map[string]int
		}{{"only gopls offers", missing}, {"only we offer", extra}} {
			byCount := slices.SortedFunc(maps.Keys(m.names), func(a, b string) int { return m.names[b] - m.names[a] })
			total := 0

			for _, c := range m.names {
				total += c
			}

			t.Logf("%s: %s %d times, most often %v", kind.name, m.what, total, byCount[:min(15, len(byCount))])
		}
	}
}
