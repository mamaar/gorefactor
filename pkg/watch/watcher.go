package watch

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

// ChangeEvent represents a single filesystem change to a .go or module file.
type ChangeEvent struct {
	Path string
	Op   fsnotify.Op
}

// Watcher watches a workspace for .go and module file changes and emits debounced batches.
type Watcher struct {
	rootPath string
	debounce time.Duration
	logger   *slog.Logger
	fsw      *fsnotify.Watcher
}

// NewWatcher creates a Watcher that recursively watches rootPath for .go and
// module file changes. Hidden directories and vendor are skipped.
func NewWatcher(rootPath string, debounce time.Duration, logger *slog.Logger) (*Watcher, error) {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}

	w := &Watcher{
		rootPath: rootPath,
		debounce: debounce,
		logger:   logger,
		fsw:      fsw,
	}

	err = w.addTree(rootPath, func(string) {})
	if err != nil {
		_ = fsw.Close()
		return nil, err
	}

	return w, nil
}

// addTree watches dir and every directory below it that the go tool does not
// ignore, and calls found with each file in them.
func (w *Watcher) addTree(dir string, found func(path string)) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("add dirs: %w", err)
		}

		if !d.IsDir() {
			found(path)
			return nil
		}

		if analysis.InSkippedDir(w.rootPath, path) {
			return filepath.SkipDir
		}

		return w.fsw.Add(path)
	})
}

// Run is the main event loop. It reads fsnotify events, filters them,
// debounces rapid edits, and sends batched ChangeEvents to out.
// It blocks until ctx is cancelled or an unrecoverable fsnotify error occurs.
func (w *Watcher) Run(ctx context.Context, out chan<- []ChangeEvent) error {
	pending := make(map[string]fsnotify.Op)
	timer := time.NewTimer(w.debounce)
	timer.Stop() // don't fire until we have events

	for {
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()

		case ev, ok := <-w.fsw.Events:
			if !ok {
				return nil
			}

			if w.accept(ev) {
				pending[ev.Name] = ev.Op

				timer.Reset(w.debounce)
			}
			// A new directory may hold files before it is watched.
			if ev.Op&fsnotify.Create != 0 {
				w.addCreated(ev.Name, func(path string) {
					if watched(path) {
						pending[path] = fsnotify.Create

						timer.Reset(w.debounce)
					}
				})
			}

		case err, ok := <-w.fsw.Errors:
			if !ok {
				return nil
			}

			w.logger.Error("fsnotify error", "err", err)

		case <-timer.C:
			if len(pending) == 0 {
				continue
			}

			batch := make([]ChangeEvent, 0, len(pending))
			for p, op := range pending {
				batch = append(batch, ChangeEvent{Path: p, Op: op})
			}

			pending = make(map[string]fsnotify.Op)

			select {
			case out <- batch:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

// Close shuts down the underlying fsnotify watcher.
func (w *Watcher) Close() error {
	return w.fsw.Close()
}

// accept returns true if the event is for a watched file and carries a relevant op.
func (w *Watcher) accept(ev fsnotify.Event) bool {
	return watched(ev.Name) && ev.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) != 0
}

func watched(path string) bool {
	return strings.HasSuffix(path, ".go") || analysis.IsModuleFile(path)
}

// addCreated watches path if it is a new directory.
func (w *Watcher) addCreated(path string, found func(path string)) {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() || analysis.InSkippedDir(w.rootPath, path) {
		return
	}

	err = w.addTree(path, found)
	if err != nil {
		w.logger.Warn("could not add to watch", "path", path, "err", err)
	}
}
