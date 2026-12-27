package lsp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// slowListing has each listing of dependencies take that many seconds.
func slowListing(t *testing.T, seconds int) {
	t.Helper()

	// A driver that takes its time to leave the listing to go list.
	driver := filepath.Join(t.TempDir(), "driver")

	err := os.WriteFile(driver, fmt.Appendf(nil, "#!/bin/sh\nsleep %d\necho '{\"NotHandled\": true}'\n", seconds), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("GOPACKAGESDRIVER", driver)
}

func TestServe_TheFirstAnswerDoesNotWaitForTheDependenciesOfEveryModule(t *testing.T) {
	slowListing(t, 3)

	const source = "package m\n\nimport \"fmt\"\n\nfunc F() { fmt.Println() }\n"

	files := map[string]string{}
	for i := range 5 {
		files[fmt.Sprintf("m%d/go.mod", i)] = fmt.Sprintf("module example.com/m%d\n\ngo 1.24\n", i)
		files[fmt.Sprintf("m%d/m.go", i)] = source
	}

	root := writeFiles(t, files)
	path := filepath.Join(root, "m4/m.go")
	c := connect(t)
	started := time.Now()

	c.start(t, root)
	// Long enough for the modules to be loaded and the first listing to be under way.
	time.Sleep(time.Second)
	c.didOpen(t, path, source)
	decoded(t, c.ask(t, "textDocument/definition", at(path, 4, 5)))

	// Listing all five takes 15 seconds.
	if took := time.Since(started); took > 11*time.Second {
		t.Errorf("answered after %s", took)
	}
}

func TestServe_ExitDoesNotWaitForWorkUnderWay(t *testing.T) {
	slowListing(t, 8)

	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": "package a\n\nimport _ \"fmt\"\n"})
	c := connect(t)
	c.start(t, root)
	// Long enough for the listing to be under way.
	time.Sleep(time.Second)
	c.ask(t, "shutdown", nil)

	started := time.Now()

	c.send(t, map[string]any{"method": "exit"})

	err := <-c.served
	if err != nil {
		t.Fatal(err)
	}

	if took := time.Since(started); took > 3*time.Second {
		t.Errorf("exited after %s", took)
	}
}

func TestServe_ALaterSaveEndsTheAnalysisOfAnEarlierOne(t *testing.T) {
	slowListing(t, 3)

	root := writeFiles(t, map[string]string{"go.mod": goModFile, "a.go": findings})
	path, broken := filepath.Join(root, "a.go"), filepath.Join(root, "b/b.go")
	c := editor(t, root)

	c.didOpen(t, path, findings)
	c.publishedFor(t, path, mentions("errmsgstyle"))

	save := func(path string) {
		c.send(t, map[string]any{"method": "textDocument/didSave", "params": map[string]any{
			"textDocument": map[string]any{"uri": uriOf(path)},
		}})
	}
	save(path)
	// Long enough for the analysis to have read the files and be listing.
	time.Sleep(time.Second)

	// With this the module does not compile, so that only the analysis of the
	// first save would find anything in it.
	err := os.MkdirAll(filepath.Dir(broken), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(broken, []byte("package b\n\nvar x int = \"\"\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	save(broken)

	got := c.publishedFor(t, path, mentions("errmsgstyle"))
	if mentions("unusedexport")(got) {
		t.Errorf("published by the analysis of the first save:\n%s", strings.Join(lines(got.Diagnostics), "\n"))
	}
}
