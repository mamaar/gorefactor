package tests_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mamaar/gorefactor/tests/mcptest"
)

func TestWorkspaceStatus_FollowsAGoModEditedAfterLoad(t *testing.T) {
	dir := writeStaleFixture(t)

	sess := mcptest.Dial(context.Background(), t, mcpTransport(), dir)
	defer sess.Close()

	err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/renamed\n\ngo 1.22\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	got := callJSON(t, sess, "workspace_status", map[string]any{})["module"]
	if got != "example.com/renamed" {
		t.Errorf("module = %v, want example.com/renamed", got)
	}
}
