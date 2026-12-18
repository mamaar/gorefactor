package mcp

import (
	"errors"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// A set without views makes every handler that asks for the workspace panic
// while it holds the read lock.
func TestRegisteredTools_PanicReleasesLock(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	state := NewMCPServer(logger)
	state.set = &analysis.WorkspaceSet{}

	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "t", Version: "1"}, nil)
	RegisterAllTools(server, state)

	here, there := mcpsdk.NewInMemoryTransports()

	go func() { _ = server.Run(t.Context(), there) }()

	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "t", Version: "1"}, nil).Connect(t.Context(), here, nil)
	if err != nil {
		t.Fatal(err)
	}

	// What a tool needs besides its required arguments to get to the workspace.
	extra := map[string]map[string]any{
		"add_context_parameter": {"function_name": "x", "source_file": "x"},
		"mutation_run":          {"package": "x"},
	}
	// These return an error before they ask for the workspace.
	noPanic := []string{"detect_cycles", "load_workspace", "mutation_report"}

	for tool, err := range session.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}

		args := requiredArgs(tool.InputSchema.(map[string]any)).(map[string]any)
		maps.Copy(args, extra[tool.Name])

		res, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: tool.Name, Arguments: args})
		if err == nil && res.IsError {
			err = errors.New(res.Content[0].(*mcpsdk.TextContent).Text)
		}

		panicked := err != nil && strings.Contains(err.Error(), "panic")
		if panicked == slices.Contains(noPanic, tool.Name) {
			t.Errorf("%s: panicked is %v (%v)", tool.Name, panicked, err)
		}

		if !state.mu.TryLock() {
			t.Errorf("%s: the lock is still held after a panic", tool.Name)

			state.mu.RUnlock()

			continue
		}

		state.mu.Unlock()
	}
}

// requiredArgs returns a value with the required properties of schema.
func requiredArgs(schema map[string]any) any {
	kind := schema["type"]

	kinds, ok := kind.([]any) // ["null", "array"]
	if ok {
		kind = kinds[len(kinds)-1]
	}

	switch kind {
	case "object":
		obj := make(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		required, _ := schema["required"].([]any)

		for _, name := range required {
			obj[name.(string)] = requiredArgs(props[name.(string)].(map[string]any))
		}

		return obj
	case "array":
		return []any{requiredArgs(schema["items"].(map[string]any))}
	case "integer":
		return 1
	case "boolean":
		return false
	default:
		return "x"
	}
}
