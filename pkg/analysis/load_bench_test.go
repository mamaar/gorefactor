package analysis_test

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/fsnotify/fsnotify"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/watch"
)

func loadRepo(b *testing.B) *analysis.WorkspaceSet {
	b.Helper()

	root, err := filepath.Abs("../..")
	if err != nil {
		b.Fatal(err)
	}

	set, err := analysis.LoadWorkspaceSet(root, analysis.DefaultBuildConfig(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		b.Fatal(err)
	}

	return set
}

func checkAll(set *analysis.WorkspaceSet) {
	v := set.Primary()
	for _, pkg := range v.Workspace.Packages {
		v.Parser.EnsureTypeChecked(v.Workspace, pkg)
	}
}

// BenchmarkLoad loads this repository and type-checks all of it. Point GOCACHE
// at an empty directory and use -benchtime=1x for a cold run.
func BenchmarkLoad(b *testing.B) {
	for b.Loop() {
		checkAll(loadRepo(b))
	}
}

// BenchmarkReload type-checks what one changed file makes stale, for a package
// many others import and for one that none do.
func BenchmarkReload(b *testing.B) {
	for name, file := range map[string]string{"hub": "pkg/types/workspace.go", "leaf": "internal/lsp/rpc.go"} {
		b.Run(name, func(b *testing.B) {
			set := loadRepo(b)
			checkAll(set)

			updater := watch.NewUpdater(set, slog.New(slog.NewTextHandler(io.Discard, nil)))
			change := []watch.ChangeEvent{{Path: filepath.Join(set.Primary().Workspace.RootPath, file), Op: fsnotify.Write}}

			for b.Loop() {
				updater.HandleChanges(change)
				checkAll(set)
			}
		})
	}
}
