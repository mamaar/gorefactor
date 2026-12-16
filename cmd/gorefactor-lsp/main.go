// Command gorefactor-lsp is a language server for navigating Go code, on
// standard input and output.
package main

import (
	"log"
	"log/slog"
	"os"

	"github.com/mamaar/gorefactor/internal/lsp"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))

	err := lsp.Serve(os.Stdin, os.Stdout, logger)
	if err != nil {
		log.Fatal(err)
	}
}
