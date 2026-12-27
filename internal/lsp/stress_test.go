package lsp

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	modulerules "github.com/mamaar/gorefactor/pkg/analyzers/module"
	"github.com/mamaar/gorefactor/pkg/navigation"
)

// The texts the files of the stress test take; the first of each is what is on
// disk at the start.
var stressTexts = map[string][]string{
	"app/a.go": {
		"package a\n\nimport (\n\t\"example.com/app/b\"\n\t\"example.com/lib\"\n)\n\nvar A int = b.V + lib.F()\n",
		"package a\n\nimport \"example.com/app/b\"\n\nvar A int = b.W\n",
		"package a\n\nvar A int = \"\"\n",
		"packag a\n",
	},
	"app/a_test.go": {
		"package a_test\n\nimport \"example.com/app/b\"\n\nvar _ int = b.V\n",
		"package a_test\n\nimport \"example.com/app\"\n\nvar _ = a.A\n",
	},
	"app/b/b.go": {
		"package b\n\nvar V = 1\n",
		"package b\n\nvar W = 1\n",
		"package b\n\nvar V = \"\"\n",
		"packag b\n",
		"package b\n\nimport \"example.com/lib\"\n\nvar V = lib.F()\n",
	},
	"app/b/c.go": {
		"package b\n",
		"package b\n\nvar X int = \"\"\n",
		"package b\n\nfunc unused() {}\n",
	},
	"lib/lib.go": {
		"package lib\n\nfunc F() int { return 1 }\n",
		"package lib\n\nfunc F() string { return \"\" }\n",
		"package lib\n\nfunc G() int { return 1 }\n",
		"packag lib\n",
	},
}

// stressed is a client whose server's messages are read as they come.
type stressed struct {
	*client

	mu     sync.Mutex
	latest map[string][]diagnostic // by URI
	heard  time.Time
}

func (c *stressed) read() {
	for {
		m, err := readMessage(c.out)
		if err != nil {
			return
		}

		var p published

		c.mu.Lock()

		c.heard = time.Now()
		if m.Method == "textDocument/publishDiagnostics" && json.Unmarshal(m.Params, &p) == nil {
			c.latest[p.URI] = p.Diagnostics
		}
		c.mu.Unlock()
	}
}

func (c *stressed) quietFor(d time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return time.Since(c.heard) > d
}

func (c *stressed) lastPush(uri string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return settledLines(c.latest[uri])
}

// settledLines renders diagnostics without those of the module analyzers, which a
// server has only once a file is saved.
func settledLines(diagnostics []diagnostic) []string {
	var names []string

	for _, a := range navigation.ModuleAnalyzers {
		if slices.Contains(a.Requires, modulerules.Analyzer) {
			names = append(names, a.Name)
		}
	}

	out := lines(slices.DeleteFunc(slices.Clone(diagnostics), func(d diagnostic) bool { return slices.Contains(names, d.Source) }))
	slices.Sort(out)

	return out
}

// TestServe_TheLastPushIsWhatAFreshServerFinds does random things for
// STRESS_FOR, a few seconds by default, comparing after each burst.
func TestServe_TheLastPushIsWhatAFreshServerFinds(t *testing.T) {
	length, err := time.ParseDuration(os.Getenv("STRESS_FOR"))
	if err != nil {
		length = 3 * time.Second
	}

	seed, err := strconv.ParseUint(os.Getenv("STRESS_SEED"), 10, 64)
	if err != nil {
		seed = rand.Uint64()
	}

	for name, clientWatches := range map[string]bool{"client watches": true, "server watches": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Logf("STRESS_SEED=%d", seed)
			stress(t, rand.New(rand.NewPCG(seed, 0)), length, clientWatches)
		})
	}
}

func stress(t *testing.T, random *rand.Rand, length time.Duration, clientWatches bool) {
	t.Helper()

	names := []string{"app/a.go", "app/a_test.go", "app/b/b.go", "app/b/c.go", "lib/lib.go"}
	files := map[string]string{
		"app/go.mod": "module example.com/app\n\ngo 1.24\n\nrequire example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n",
		"lib/go.mod": "module example.com/lib\n\ngo 1.24\n",
	}

	for _, name := range names {
		files[name] = stressTexts[name][0]
	}

	root := writeFiles(t, files)

	start := watchingEditor
	if !clientWatches {
		start = editor
	}

	c := &stressed{client: start(t, root), latest: map[string][]diagnostic{}, heard: time.Now()}
	go c.read()

	open := map[string]string{} // the texts of the open documents
	version, id := 0, 0
	path := func(name string) string { return filepath.Join(root, name) }
	document := func(method, name string, params map[string]any) {
		if params == nil {
			params = map[string]any{}
		}

		if params["textDocument"] == nil {
			params["textDocument"] = map[string]any{"uri": uriOf(path(name))}
		}

		c.send(t, map[string]any{"method": method, "params": params})
	}
	onDisk := func(name string, kind int) {
		if clientWatches {
			c.changed(t, kind, path(name))
		}
	}
	write := func(name, text string) {
		_, err := os.Stat(path(name))

		kind := 2
		if err != nil {
			kind = created
		}

		err = os.WriteFile(path(name), []byte(text), 0o644)
		if err != nil {
			t.Fatal(err)
		}

		onDisk(name, kind)
	}

	act := func() {
		name := names[random.IntN(len(names))]
		text := stressTexts[name][random.IntN(len(stressTexts[name]))]
		current, isOpen := open[name]

		switch random.IntN(10) {
		case 0, 1, 8, 9: // the most common, as each leaves a document to compare
			version++
			if isOpen {
				document("textDocument/didChange", name, map[string]any{
					"textDocument":   map[string]any{"uri": uriOf(path(name)), "version": version},
					"contentChanges": []map[string]any{{"text": text}},
				})
			} else {
				c.didOpen(t, path(name), text)
			}

			open[name] = text
		case 2:
			if isOpen {
				write(name, current)
				document("textDocument/didSave", name, nil)
			}
		case 3:
			if isOpen {
				document("textDocument/didClose", name, nil)
				delete(open, name)
			}
		case 4:
			write(name, text)
		case 5:
			err := os.Remove(path(name))
			if err == nil {
				onDisk(name, deleted)
			}
		case 6:
			write([]string{"app/x.o", "app/b/x.log"}[random.IntN(2)], "x")
		case 7:
			id++
			c.send(t, map[string]any{"id": 1000 + id, "method": "textDocument/diagnostic", "params": map[string]any{
				"textDocument": map[string]any{"uri": uriOf(path(name))},
			}})

			if random.IntN(2) == 0 {
				c.send(t, map[string]any{"method": "$/cancelRequest", "params": map[string]any{"id": 1000 + id}})
			}
		}

		time.Sleep(time.Duration(random.IntN(400)) * time.Millisecond)
	}

	compare := func() {
		// Longer than it takes to notice a change, settle and analyze.
		for !c.quietFor(2 * time.Second) {
			time.Sleep(100 * time.Millisecond)
		}

		fresh := connect(t)
		fresh.start(t, root)

		for name, text := range open {
			fresh.didOpen(t, path(name), text)
		}

		for name, text := range open {
			r := fresh.ask(t, "textDocument/diagnostic", map[string]any{"textDocument": map[string]any{"uri": uriOf(path(name))}})
			want := settledLines(result[report](t, r).Items)

			got := c.lastPush(uriOf(path(name)))
			// The push may still be on its way: a listing of dependencies is slow.
			for deadline := time.Now().Add(30 * time.Second); !slices.Equal(got, want) && time.Now().Before(deadline); {
				time.Sleep(100 * time.Millisecond)

				got = c.lastPush(uriOf(path(name)))
			}

			if !slices.Equal(got, want) {
				t.Errorf("%s, text %q: last push:\n%s\nfresh server:\n%s", name, text, strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		}

		_ = fresh.in.Close()
	}

	for end := time.Now().Add(length); ; {
		// Short, so that few changes hide that one was not followed.
		for range 1 + random.IntN(3) {
			act()
		}

		compare()

		if t.Failed() || time.Now().After(end) {
			return
		}
	}
}
