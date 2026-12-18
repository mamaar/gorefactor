package tests_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/mamaar/gorefactor/internal/mcp"
	"github.com/mamaar/gorefactor/tests/mcptest"
)

const reloadCount = 30

// openFDs returns the number of descriptors this process holds, or skips the
// test where the platform exposes no listing.
func openFDs(t *testing.T) int {
	t.Helper()

	for _, dir := range []string{"/dev/fd", "/proc/self/fd"} {
		n, ok := countEntries(dir)
		if ok {
			return n
		}
	}

	t.Skip("no /dev/fd or /proc/self/fd on this platform")

	return 0
}

// countEntries counts directory entries by name; os.ReadDir fails on /dev/fd
// on darwin because it stats entries that include its own descriptor.
func countEntries(dir string) (int, bool) {
	f, err := os.Open(dir)
	if err != nil {
		return 0, false
	}
	defer func() { _ = f.Close() }()

	names, err := f.Readdirnames(-1)

	return len(names), err == nil
}

// settledGoroutines waits for goroutines to exit and returns the final count.
func settledGoroutines(want int) int {
	n := runtime.NumGoroutine()
	for deadline := time.Now().Add(3 * time.Second); n > want && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)

		n = runtime.NumGoroutine()
	}

	return n
}

func reloadFixture(t *testing.T) string {
	t.Helper()

	files := map[string]string{}
	for i := range 20 {
		files[fmt.Sprintf("p%d/a.go", i)] = fmt.Sprintf("package p%d\n\ntype T struct{}\n\nfunc (T) M() {}\n", i)
		files[fmt.Sprintf("p%d/a_test.go", i)] = fmt.Sprintf("package p%d\n\nimport \"testing\"\n\nfunc TestT(t *testing.T) { T{}.M() }\n", i)
	}

	return writeInlineWorkspace(t, files)
}

func assertNoGrowth(t *testing.T, fdsBefore, goroutinesBefore int) {
	t.Helper()

	got := settledGoroutines(goroutinesBefore)
	if got > goroutinesBefore {
		t.Errorf("goroutines grew from %d to %d across %d reloads", goroutinesBefore, got, reloadCount)
	}

	fdsAfter := openFDs(t)
	t.Logf("fds %d -> %d", fdsBefore, fdsAfter)

	if fdsAfter > fdsBefore+8 {
		t.Errorf("open fds grew from %d to %d across %d reloads", fdsBefore, fdsAfter, reloadCount)
	}
}

func TestLoadWorkspace_ReloadDoesNotLeakDescriptorsOrGoroutines(t *testing.T) {
	dir := reloadFixture(t)
	s := mcp.NewMCPServer(slog.New(slog.NewTextHandler(io.Discard, nil)))

	_, err := s.LoadWorkspace(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	fdsBefore, goroutinesBefore := openFDs(t), runtime.NumGoroutine()

	for range reloadCount {
		_, err := s.LoadWorkspace(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
	}

	s.Close()
	assertNoGrowth(t, fdsBefore, goroutinesBefore)
}

func TestLoadWorkspace_FailedLoadKeepsTheWatcherWithoutLeaking(t *testing.T) {
	dir := reloadFixture(t)
	s := mcp.NewMCPServer(slog.New(slog.NewTextHandler(io.Discard, nil)))
	fdsBefore, goroutinesBefore := openFDs(t), runtime.NumGoroutine()

	_, err := s.LoadWorkspace(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	for range reloadCount {
		_, err = s.LoadWorkspace(context.Background(), dir+"/does-not-exist")
		if err == nil {
			t.Fatal("expected load of a missing path to fail")
		}
	}

	added := filepath.Join(dir, "p0", "added.go")
	mustWrite(t, added, "package p0\n\nfunc Added() {}\n")

	// Called without the MCP middleware, so only the watcher can notice the file.
	if !eventuallyLoaded(t, s, added) {
		t.Error("file created after a failed load was not picked up by the watcher")
	}

	s.Close()
	assertNoGrowth(t, fdsBefore, goroutinesBefore)
}

func eventuallyLoaded(t *testing.T, s *mcp.MCPServer, path string) bool {
	t.Helper()

	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		s.RLock()

		ws, err := s.GetWorkspace()
		if err != nil {
			s.RUnlock()
			t.Fatal(err)
		}

		_, _, err = ws.FindFile(path)

		s.RUnlock()

		if err == nil {
			return true
		}
	}

	return false
}

func TestLoadWorkspaceTool_ReloadWithOperationsDoesNotLeak(t *testing.T) {
	dir := reloadFixture(t)
	ctx := context.Background()

	sess := mcptest.Dial(ctx, t, mcptest.InProcess(), dir)
	defer sess.Close()

	fdsBefore, goroutinesBefore := openFDs(t), runtime.NumGoroutine()

	for range reloadCount {
		callJSON(t, sess, "load_workspace", map[string]any{"path": dir})
		callJSON(t, sess, "rename_method", map[string]any{"type_name": "T", "method_name": "M", "new_method_name": "N", "dry_run": true})
	}

	assertNoGrowth(t, fdsBefore, goroutinesBefore)
}
