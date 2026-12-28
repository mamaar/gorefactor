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

// What an editor asks for at every edit or move of the cursor has to stay far
// below what is noticed. Each limit is some ten times what the method takes, in
// the processor time of this process, which other programs do not take from.
// Waiting takes none, so the fastest round is also held to fasterThan of them.
const (
	rechecked  = 3 * time.Second // checking the package again, the collector included
	unchecked  = 200 * time.Millisecond
	fasterThan = 5
)

func TestServe_DisplayKeepsUpOnTheLargestFiles(t *testing.T) {
	if testing.Short() {
		t.Skip("loads this repository")
	}

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	c := connect(t)

	r := c.ask(t, "initialize", map[string]any{
		"rootUri": uriOf(root), "capabilities": coloursKnown, "initializationOptions": allHints,
	})
	if r.Error != nil {
		t.Fatal(r.Error)
	}

	c.send(t, map[string]any{"method": "initialized", "params": map[string]any{}})

	for _, file := range []string{"pkg/refactor/operations.go", "pkg/analysis/parser.go", "pkg/analysis/symbols.go"} {
		path := filepath.Join(root, file)

		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		uri, version := uriOf(path), 1
		c.send(t, map[string]any{"method": "textDocument/didOpen", "params": map[string]any{
			"textDocument": map[string]any{"uri": uri, "languageId": "go", "version": version, "text": string(content)},
		}})

		lines := strings.Split(string(content), "\n")
		// In the arguments of a call near the end.
		line := len(lines) - 1
		for line > 0 && !strings.Contains(lines[line], "fmt.Sprintf(") {
			line--
		}

		at := position{Line: line, Character: strings.Index(lines[line], "Sprintf(") + len("Sprintf(")}
		document := map[string]any{"uri": uri}
		name := map[string]any{"textDocument": document, "position": position{Line: line, Character: strings.Index(lines[line], "fmt.")}}
		whole := map[string]any{"textDocument": document, "range": span{End: position{Line: len(lines) - 1}}}
		here := map[string]any{"textDocument": document, "position": at}

		for _, request := range []struct {
			method            string
			params            map[string]any
			median, afterEdit time.Duration
		}{
			{"textDocument/documentHighlight", name, 10 * time.Millisecond, rechecked},
			{"textDocument/signatureHelp", here, 20 * time.Millisecond, rechecked},
			{"textDocument/foldingRange", whole, 25 * time.Millisecond, unchecked},
			{"textDocument/selectionRange", map[string]any{"textDocument": document, "positions": []position{at}}, 15 * time.Millisecond, unchecked},
			{"textDocument/documentLink", whole, 40 * time.Millisecond, unchecked},
			{"textDocument/inlayHint", whole, 25 * time.Millisecond, rechecked},
			{"textDocument/semanticTokens/full", whole, 120 * time.Millisecond, rechecked},
		} {
			ask := func() (time.Duration, time.Duration) {
				start, wall := processorTime(t), time.Now()

				r := c.ask(t, request.method, request.params)

				took, elapsed := processorTime(t)-start, time.Since(wall)

				var empty []json.RawMessage
				if r.Error != nil || string(r.Result) == "null" || json.Unmarshal(r.Result, &empty) == nil && len(empty) == 0 {
					t.Fatalf("%s of %s: %.100s %v", request.method, file, r.Result, r.Error)
				}

				return took, elapsed
			}

			// Loading the modules is no part of an answer.
			ask()

			version++
			c.send(t, map[string]any{"method": "textDocument/didChange", "params": map[string]any{
				"textDocument":   map[string]any{"uri": uri, "version": version},
				"contentChanges": []map[string]any{{"text": string(content) + strings.Repeat("\n", version)}},
			}})

			first, firstElapsed := ask()

			var times, elapsed []time.Duration

			for range 9 {
				took, wall := ask()
				times, elapsed = append(times, took), append(elapsed, wall)
			}

			slices.Sort(times)
			slices.Sort(elapsed)

			median := times[len(times)/2]
			t.Logf("%s %s: after an edit %v (%v of processor), then a median of %v (%v of processor)",
				file, request.method, firstElapsed.Round(time.Millisecond), first.Round(time.Millisecond),
				elapsed[len(elapsed)/2].Round(100*time.Microsecond), median.Round(100*time.Microsecond))

			// The race detector makes everything several times slower.
			if !raceDetected() && (median > request.median || first > request.afterEdit) {
				t.Errorf("%s of %s took %v after an edit and then %v of processor time, want at most %v and %v",
					request.method, file, first, median, request.afterEdit, request.median)
			}

			if !raceDetected() && elapsed[0] > fasterThan*request.median {
				t.Errorf("%s of %s took %v at its fastest, want at most %v", request.method, file, elapsed[0], fasterThan*request.median)
			}
		}
	}
}
