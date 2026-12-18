package mcp

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// A job outlives the call that started it, reports progress to a client that
// asks, makes way for the next one and ends with the server.
func TestMutationRun_InBackground(t *testing.T) {
	dir := t.TempDir()

	for name, content := range map[string]string{
		"go.mod":    "module example.com/slow\n\ngo 1.21\n",
		"a.go":      "package slow\n\nfunc Less(a, b int) bool { return a < b }\n",
		"a_test.go": "package slow\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestLess(t *testing.T) {\n\ttime.Sleep(20 * time.Second)\n\tLess(1, 2)\n}\n",
	} {
		err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	state := NewMCPServer(slog.New(slog.DiscardHandler))

	_, err := state.LoadWorkspace(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}

	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "test"}, nil)
	RegisterAllTools(server, state)

	here, there := mcpsdk.NewInMemoryTransports()

	_, err = server.Connect(t.Context(), there, nil)
	if err != nil {
		t.Fatal(err)
	}

	progress := make(chan float64, 100)
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test"}, &mcpsdk.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcpsdk.ProgressNotificationClientRequest) { progress <- req.Params.Total },
	})

	session, err := client.Connect(t.Context(), here, nil)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = session.Close() }()

	params := &mcpsdk.CallToolParams{Name: "mutation_run", Arguments: map[string]any{"file": "a.go", "wait_seconds": 2}}
	params.SetProgressToken("p")

	start := time.Now()

	res, err := session.CallTool(t.Context(), params)
	if err != nil || res.IsError {
		t.Fatalf("mutation_run: %v %v", res, err)
	}

	if len(progress) == 0 || <-progress == 0 {
		t.Error("no progress with a total")
	}

	first, err := state.mutation.get("mut-1")
	if err != nil || first.done() {
		t.Fatalf("the job does not run on: %v", err)
	}

	_, err = session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: "mutation_run", Arguments: map[string]any{"file": "a.go", "wait_seconds": 1}})
	if err != nil {
		t.Fatal(err)
	}

	second, err := state.mutation.get("")
	if err != nil || !first.done() || second.id != "mut-2" || second.done() {
		t.Errorf("a second job does not replace the first: %v", err)
	}

	state.Close()

	if !second.done() || time.Since(start) > 15*time.Second {
		t.Error("closing the server does not end the job")
	}
}
