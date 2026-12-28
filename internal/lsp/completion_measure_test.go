package lsp

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"testing"
	"time"
)

// deletion is a file with the name after one dot taken out.
type deletion struct {
	path, name, place string
	text              string
	at                position
}

// deletions returns every nth selector of the files of dir, its name deleted,
// and the text of each file.
func deletions(t *testing.T, dir string, nth int) ([]deletion, map[string]string) {
	t.Helper()

	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}

	var out []deletion

	files := make(map[string]string)
	count := 0

	for _, path := range paths {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		files[path] = string(content)
		fset := token.NewFileSet()

		file, err := parser.ParseFile(fset, path, content, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}

		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}

			count++
			if count%nth != 0 {
				return true
			}

			from, to := fset.Position(sel.Sel.Pos()), fset.Position(sel.Sel.End())
			text := string(content[:from.Offset]) + string(content[to.Offset:])
			out = append(out, deletion{
				path: path, name: sel.Sel.Name, place: filepath.Base(path) + ":" + from.String()[len(path)+1:],
				text: text, at: utf16Encoding.position([]byte(text), from.Offset),
			})

			return true
		})
	}

	return out, files
}

// The plan's target is for the time taken on a quiet machine, which is
// reported. The test holds the server to the processor time of this process,
// which grows only to about twice on a busy machine: it catches a server three
// times slower.
const (
	completionMedian = 150 * time.Millisecond
	completionSlow   = 800 * time.Millisecond // the collector's threads count too
	// Waiting takes no processor time, so the faster answers are also timed.
	completionElapsed = 300 * time.Millisecond
	completionHits    = 80 // percent with the name in the first five
)

func TestServe_CompletionFindsTheDeletedName(t *testing.T) {
	if testing.Short() {
		t.Skip("loads this repository")
	}

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	// Every tenth takes most of a minute, so a sample of those is the default.
	nth := 100
	if os.Getenv("COMPLETION_MEASURE_ALL") != "" {
		nth = 10
	}

	places, files := deletions(t, filepath.Join(root, "pkg", "refactor"), nth)
	c := connect(t)
	c.start(t, root)

	open := func(path string) {
		c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
			"textDocument": map[string]any{"uri": uriOf(path), "languageId": "go", "version": 1, "text": files[path]},
		}})
	}

	version := 1
	change := func(path, text string) {
		version++

		c.send(t, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
			"textDocument":   map[string]any{"uri": uriOf(path), "version": version},
			"contentChanges": []map[string]any{{"text": text}},
		}})
	}

	complete := func(d deletion) []string {
		r := c.ask(t, "textDocument/completion", map[string]any{
			"textDocument": map[string]any{"uri": uriOf(d.path)}, "position": d.at,
		})
		if r.Error != nil {
			t.Fatalf("%s: %v", d.place, r.Error)
		}

		var list completed

		err := json.Unmarshal(r.Result, &list)
		if err != nil {
			t.Fatal(err)
		}

		return list.labels()
	}

	for path := range files {
		open(path)
	}

	// Loading the modules is no part of an answer.
	complete(places[0])

	var (
		first, five int
		times, used []time.Duration
		missed      []string
		last        string
	)

	for _, d := range places {
		if last != "" && last != d.path {
			change(last, files[last])
		}

		last = d.path
		var labels []string

		change(d.path, files[d.path])

		start, processor := time.Now(), processorTime(t)

		change(d.path, d.text)
		labels = complete(d)

		times, used = append(times, time.Since(start)), append(used, processorTime(t)-processor)

		at := slices.Index(labels, d.name)
		switch {
		case at == 0:
			first++
			five++
		case at > 0 && at < 5:
			five++
		default:
			missed = append(missed, d.place+" "+d.name+" "+jsonOf(head5(labels))+" "+jsonOf(at))
		}
	}

	slices.Sort(times)
	slices.Sort(used)

	median, p95, most := times[len(times)/2], times[len(times)*95/100], times[len(times)-1]
	processor, processor95 := used[len(used)/2], used[len(used)*95/100]
	hits := 100 * float64(five) / float64(len(places))

	t.Logf("%d places: %.1f%% in the first five, %.1f%% first; median %v, 95th percentile %v, at most %v; "+
		"of processor a median of %v, 95th percentile %v",
		len(places), hits, 100*float64(first)/float64(len(places)), median, p95, most, processor, processor95)

	if testing.Verbose() {
		for _, m := range missed {
			t.Log(m)
		}
	}

	if hits < completionHits {
		t.Errorf("%.1f%% in the first five, want %d%%", hits, completionHits)
	}

	// The race detector makes everything several times slower.
	if !raceDetected() && times[len(times)/10] > completionElapsed {
		t.Errorf("nine answers in ten took over %v, want at most %v", times[len(times)/10], completionElapsed)
	}

	if !raceDetected() && (processor > completionMedian || processor95 > completionSlow) {
		t.Errorf("a median of %v and a 95th percentile of %v of processor time, want at most %v and %v",
			processor, processor95, completionMedian, completionSlow)
	}
}

func raceDetected() bool {
	info, ok := debug.ReadBuildInfo()

	return ok && slices.ContainsFunc(info.Settings, func(s debug.BuildSetting) bool { return s.Key == "-race" && s.Value == "true" })
}

func jsonOf(v any) string {
	out, _ := json.Marshal(v)
	return string(out)
}
