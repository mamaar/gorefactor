package lsp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
