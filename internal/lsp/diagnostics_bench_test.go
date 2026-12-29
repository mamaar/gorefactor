package lsp

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// within is how soon a hover must be answered while diagnostics are worked out.
const within = 300 * time.Millisecond

// BenchmarkHoverDuringDiagnostics asks for a hover while the analyzers run on
// pkg/refactor, the text untouched or edited just before.
func BenchmarkHoverDuringDiagnostics(b *testing.B) {
	root, err := filepath.Abs("../..")
	if err != nil {
		b.Fatal(err)
	}

	path := filepath.Join(root, "pkg/refactor/engine.go")

	content, err := os.ReadFile(path)
	if err != nil {
		b.Fatal(err)
	}

	text := string(content)
	before := text[:strings.Index(text, "func CreateEngineWithConfig(")+len("func ")]
	asked := map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
		"position":     utf16Encoding.position(content, len(before)),
	}

	c := connect(b)
	c.initialize(b, map[string]any{
		"rootUri":      uriOf(root),
		"capabilities": map[string]any{"textDocument": map[string]any{"publishDiagnostics": map[string]any{}}},
	})
	c.didOpen(b, path, text)

	version := 1
	edit := func() {
		version++
		c.send(b, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
			"textDocument":   map[string]any{"uri": uriOf(path), "version": version},
			"contentChanges": []map[string]any{{"text": text + "\n// " + strconv.Itoa(version) + "\n"}},
		}})
	}
	// The findings are published last, the compile errors before them.
	compiled := func(p published) bool { return p.Version == version && len(p.Diagnostics) == 0 }
	analyzed := func(p published) bool { return p.Version == version && len(p.Diagnostics) > 0 }

	c.publishedFor(b, path, analyzed)

	for _, edited := range []bool{false, true} {
		b.Run(map[bool]string{false: "unchanged", true: "edited"}[edited], func(b *testing.B) {
			var worst, analysis time.Duration

			for i := range b.N {
				edit()
				c.publishedFor(b, path, compiled)

				started := time.Now()

				time.Sleep(time.Duration(i%10) * 30 * time.Millisecond) // into the analysis

				if edited {
					edit()
				}

				asking := time.Now()
				c.lastID++
				c.send(b, map[string]any{"id": c.lastID, "method": "textDocument/hover", "params": asked})

				done := false

				for {
					r := c.receive(b)
					if r.Method == "textDocument/publishDiagnostics" {
						var p published

						err := json.Unmarshal(r.Params, &p)
						if err != nil {
							b.Fatal(err)
						}

						done = done || analyzed(p)
					}

					if r.Method != "" {
						continue
					}

					if r.Error != nil || !strings.Contains(string(r.Result), "CreateEngineWithConfig") {
						b.Fatalf("hover: %s %v", r.Result, r.Error)
					}

					break
				}

				worst = max(worst, time.Since(asking))

				if !done {
					c.publishedFor(b, path, analyzed)
				}

				analysis = max(analysis, time.Since(started))
			}

			b.ReportMetric(float64(worst.Microseconds())/1000, "worst-hover-ms")
			b.ReportMetric(float64(analysis.Microseconds())/1000, "worst-analysis-ms")

			if worst > within {
				b.Errorf("a hover took %s", worst)
			}
		})
	}
}

// BenchmarkEditAfterDiagnostics edits a file that much imports once its own
// diagnostics are out, at a growing delay, and asks for a hover at once: the
// work on the rest of the workspace must hold up neither.
func BenchmarkEditAfterDiagnostics(b *testing.B) {
	root, err := filepath.Abs("../..")
	if err != nil {
		b.Fatal(err)
	}

	path := filepath.Join(root, "pkg/types/workspace.go")

	content, err := os.ReadFile(path)
	if err != nil {
		b.Fatal(err)
	}

	text := string(content)
	asked := map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
		"position":     utf16Encoding.position(content, strings.Index(text, "type Workspace ")+len("type ")),
	}

	c := connect(b)
	c.initialize(b, map[string]any{
		"rootUri":      uriOf(root),
		"capabilities": map[string]any{"textDocument": map[string]any{"publishDiagnostics": map[string]any{}}},
	})
	c.didOpen(b, path, text)

	version := 1
	edit := func() {
		version++
		c.send(b, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
			"textDocument":   map[string]any{"uri": uriOf(path), "version": version},
			"contentChanges": []map[string]any{{"text": text + "\n// " + strconv.Itoa(version) + "\n"}},
		}})
	}
	// The findings, which the file has, follow the compile errors. All must be
	// read for the server to get on.
	compiled := func(p published) bool { return p.Version == version }
	analyzed := func(p published) bool { return p.Version == version && len(p.Diagnostics) > 0 }

	c.publishedFor(b, path, analyzed)

	var worstHover, worstCompiled, sumCompiled time.Duration

	for i := range b.N {
		edit()
		c.publishedFor(b, path, compiled)
		c.publishedFor(b, path, analyzed)
		time.Sleep(time.Duration(i%10) * 150 * time.Millisecond)

		started := time.Now()

		edit()

		c.lastID++
		c.send(b, map[string]any{"id": c.lastID, "method": "textDocument/hover", "params": asked})

		for answered, published := false, false; !answered || !published; {
			r := c.receive(b)

			switch r.Method {
			case "textDocument/publishDiagnostics":
				if !published && strings.Contains(string(r.Params), `"version":`+strconv.Itoa(version)) {
					published = true
					worstCompiled = max(worstCompiled, time.Since(started))
					sumCompiled += time.Since(started)
				}
			case "":
				if r.Error != nil {
					b.Fatal(r.Error)
				}

				answered = true
				worstHover = max(worstHover, time.Since(started))
			}
		}
	}

	b.ReportMetric(float64(worstHover.Microseconds())/1000, "worst-hover-ms")
	b.ReportMetric(float64(worstCompiled.Microseconds())/1000, "worst-compiled-ms")
	b.ReportMetric(float64(sumCompiled.Microseconds())/1000/float64(b.N), "mean-compiled-ms")

	if worstHover > within {
		b.Errorf("a hover took %s", worstHover)
	}
}

// BenchmarkHoverWhileTyping edits a file that much imports every 300 ms, and
// asks for a hover right after each edit.
func BenchmarkHoverWhileTyping(b *testing.B) {
	const between = 300 * time.Millisecond

	root, err := filepath.Abs("../..")
	if err != nil {
		b.Fatal(err)
	}

	path := filepath.Join(root, "pkg/types/workspace.go")

	content, err := os.ReadFile(path)
	if err != nil {
		b.Fatal(err)
	}

	text := string(content)
	asked := map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
		"position":     utf16Encoding.position(content, strings.Index(text, "type Workspace ")+len("type ")),
	}

	c := connect(b)
	c.initialize(b, map[string]any{
		"rootUri":      uriOf(root),
		"capabilities": map[string]any{"textDocument": map[string]any{"publishDiagnostics": map[string]any{}}},
	})
	c.didOpen(b, path, text)
	c.publishedFor(b, path, func(p published) bool { return len(p.Diagnostics) > 0 })

	// The server waits for what it sends to be read, also between edits.
	answers, done := make(chan reply), make(chan struct{})
	defer close(done)

	go func() {
		for {
			r, err := c.read()
			if err != nil {
				return
			}

			if r.Method != "" {
				continue
			}

			select {
			case answers <- r:
			case <-done:
				return
			}
		}
	}()

	var worst, sum time.Duration

	b.ResetTimer()

	for i := range b.N {
		next := time.After(between)

		c.send(b, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
			"textDocument":   map[string]any{"uri": uriOf(path), "version": i + 2},
			"contentChanges": []map[string]any{{"text": text + "\n// " + strconv.Itoa(i) + "\n"}},
		}})

		started := time.Now()

		c.lastID++
		c.send(b, map[string]any{"id": c.lastID, "method": "textDocument/hover", "params": asked})

		r := <-answers
		if r.Error != nil {
			b.Fatal(r.Error)
		}

		worst = max(worst, time.Since(started))
		sum += time.Since(started)

		<-next
	}

	b.ReportMetric(float64(worst.Microseconds())/1000, "worst-hover-ms")
	b.ReportMetric(float64(sum.Microseconds())/1000/float64(b.N), "mean-hover-ms")
}

// BenchmarkSaveDuringFirstPass saves the open file, later each time, while the
// unopened files of a copy of the module are first looked at, then edits it and
// asks for a hover, both once the watcher has told of the write.
func BenchmarkSaveDuringFirstPass(b *testing.B) {
	root := copyOfThisModule(b)
	path := filepath.Join(root, "pkg/types/workspace.go")

	content, err := os.ReadFile(path)
	if err != nil {
		b.Fatal(err)
	}

	text := string(content)
	asked := map[string]any{
		"textDocument": map[string]any{"uri": uriOf(path)},
		"position":     utf16Encoding.position(content, strings.Index(text, "type Workspace ")+len("type ")),
	}

	var worstHover, worstCompiled, sumHover time.Duration

	for i := range b.N {
		err := os.WriteFile(path, content, 0o644)
		if err != nil {
			b.Fatal(err)
		}

		c := connect(b)
		c.initialize(b, map[string]any{
			"rootUri":      uriOf(root),
			"capabilities": map[string]any{"textDocument": map[string]any{"publishDiagnostics": map[string]any{}}},
		})
		c.didOpen(b, path, text)

		openedAt := time.Now()

		c.lastID++
		id := c.lastID

		answered, compiled := make(chan struct{}), make(chan struct{})
		opened := make(chan struct{})

		go func() {
			first, second := sync.OnceFunc(func() { close(opened) }), sync.OnceFunc(func() { close(compiled) })

			for {
				r, err := c.read()
				if err != nil {
					return
				}

				switch {
				case r.Method == "" && r.ID == id:
					close(answered)
				case strings.Contains(string(r.Params), `"version":1`):
					first()
				case strings.Contains(string(r.Params), `"version":2`):
					second()
				}
			}
		}()

		<-opened
		// The pass starts a second after the document is opened, and the watcher
		// tells of a write after debounce: it is to do so while the pass runs.
		time.Sleep(time.Until(openedAt.Add(time.Second - debounce + time.Duration(i%8)*80*time.Millisecond)))

		// Saved as it was opened: nothing changes, and the watcher still tells.
		err = os.WriteFile(path, content, 0o644)
		if err != nil {
			b.Fatal(err)
		}

		c.send(b, map[string]any{"method": "textDocument/didSave", "params": map[string]any{
			"textDocument": map[string]any{"uri": uriOf(path)},
		}})
		time.Sleep(debounce + 20*time.Millisecond) // until the watcher has told of the write

		started := time.Now()

		c.send(b, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
			"textDocument":   map[string]any{"uri": uriOf(path), "version": 2},
			"contentChanges": []map[string]any{{"text": text + "// edited\n"}},
		}})
		c.send(b, map[string]any{"id": id, "method": "textDocument/hover", "params": asked})

		<-answered

		worstHover = max(worstHover, time.Since(started))
		sumHover += time.Since(started)

		<-compiled

		worstCompiled = max(worstCompiled, time.Since(started))

		_ = c.in.Close()
		_ = c.outW.Close()
	}

	b.ReportMetric(float64(worstHover.Microseconds())/1000, "worst-hover-ms")
	b.ReportMetric(float64(sumHover.Microseconds())/1000/float64(b.N), "mean-hover-ms")
	b.ReportMetric(float64(worstCompiled.Microseconds())/1000, "worst-compiled-ms")
}

// copyOfThisModule copies the Go and module files of this module, to write to.
func copyOfThisModule(b *testing.B) string {
	b.Helper()

	from, err := filepath.Abs("../..")
	if err != nil {
		b.Fatal(err)
	}

	to := b.TempDir()

	err = filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		name := d.Name()
		if d.IsDir() {
			if path != from && strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}

			return nil
		}

		if !strings.HasSuffix(name, ".go") && name != "go.mod" && name != "go.sum" {
			return nil
		}

		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}

		out := filepath.Join(to, rel)

		err = os.MkdirAll(filepath.Dir(out), 0o755)
		if err != nil {
			return err
		}

		return os.WriteFile(out, content, 0o644)
	})
	if err != nil {
		b.Fatal(err)
	}

	return to
}
