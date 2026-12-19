package tests_test

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mamaar/gorefactor/pkg/analysis"
	"github.com/mamaar/gorefactor/pkg/refactor"
	"github.com/mamaar/gorefactor/pkg/types"
)

var update = flag.Bool("update", false, "update golden files")

// copyFixture copies a fixture directory to a temp dir, skipping .golden and .deleted files.
func copyFixture(t *testing.T, fixtureDir string) string {
	t.Helper()

	src := filepath.Join("testdata", fixtureDir)
	dst := t.TempDir()

	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)

		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}

		if strings.HasSuffix(path, ".golden") || strings.HasSuffix(path, ".deleted") {
			return nil
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatalf("copyFixture(%s): %v", fixtureDir, err)
	}

	return dst
}

// createEngine creates a refactoring engine with SkipCompilation and AllowBreaking enabled.
func createEngine(t *testing.T) *refactor.DefaultEngine {
	t.Helper()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	return refactor.CreateEngineWithConfig(&refactor.EngineConfig{
		SkipCompilation: true,
		AllowBreaking:   true,
	}, logger)
}

// loadWorkspace loads a workspace from the given directory.
func loadWorkspace(t *testing.T, eng *refactor.DefaultEngine, dir string) *types.Workspace {
	t.Helper()

	ws, err := eng.LoadWorkspace(dir)
	if err != nil {
		t.Fatalf("LoadWorkspace(%s): %v", dir, err)
	}

	return ws
}

// buildReferenceIndex builds a reference index needed by change_signature and add_context_parameter.
func buildReferenceIndex(t *testing.T, ws *types.Workspace) *analysis.ReferenceIndex {
	t.Helper()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	resolver := analysis.NewSymbolResolver(ws, logger)

	return resolver.BuildReferenceIndex()
}

// compareGoldenFiles compares the files in tmpDir with the *.golden files of the
// fixture. A file the refactoring created or changed must have one. With
// -update it writes the golden files from tmpDir instead.
func compareGoldenFiles(t *testing.T, fixtureDir, tmpDir string) {
	t.Helper()

	srcDir := filepath.Join("testdata", fixtureDir)

	if *update {
		for _, rel := range outputFiles(t, tmpDir) {
			actual, err := os.ReadFile(filepath.Join(tmpDir, rel))
			if err != nil {
				t.Fatal(err)
			}

			mustWrite(t, filepath.Join(srcDir, rel+".golden"), normalizeTempPaths(string(actual), tmpDir))
		}

		return
	}

	for _, rel := range outputFiles(t, tmpDir) {
		_, err := os.Stat(filepath.Join(srcDir, rel+".golden"))
		if err == nil {
			continue
		}

		actual, err := os.ReadFile(filepath.Join(tmpDir, rel))
		if err != nil {
			t.Fatal(err)
		}

		source, err := os.ReadFile(filepath.Join(srcDir, rel))
		if err != nil || !bytes.Equal(source, actual) {
			t.Errorf("%s was created or changed but has no golden file:\n%s", rel, actual)
		}
	}

	// Normal mode: compare actual output against existing golden files.
	found := 0

	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() || !strings.HasSuffix(path, ".golden") {
			return nil
		}

		found++

		rel, _ := filepath.Rel(srcDir, path)
		actualRel := strings.TrimSuffix(rel, ".golden")
		actualPath := filepath.Join(tmpDir, actualRel)

		actual, err := os.ReadFile(actualPath)
		if err != nil {
			t.Errorf("cannot read actual file %s: %v", actualPath, err)
			return nil
		}

		golden, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("cannot read golden file %s: %v", path, err)
			return nil
		}

		// Normalize temp dir paths so golden files don't embed host-specific paths.
		actualStr := normalizeTempPaths(string(actual), tmpDir)
		goldenStr := normalizeTempPaths(string(golden), tmpDir)

		if actualStr != goldenStr {
			t.Errorf("mismatch for %s:\n%s", actualRel, unifiedDiff(goldenStr, actualStr))
		}

		return nil
	})
	if err != nil {
		t.Fatalf("walking golden files: %v", err)
	}

	if found == 0 {
		t.Fatal("no golden files found")
	}
}

// outputFiles lists the files in dir relative to it, without go.mod, which no
// refactoring writes.
func outputFiles(t *testing.T, dir string) []string {
	t.Helper()

	var files []string

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == "go.mod" {
			return err
		}

		rel, err := filepath.Rel(dir, path)
		files = append(files, rel)

		return err
	})
	if err != nil {
		t.Fatalf("walking %s: %v", dir, err)
	}

	return files
}

// normalizeTempPaths replaces occurrences of the temp directory path (and
// any path that looks like a Go test temp dir) with a stable placeholder,
// so golden files don't depend on the host or run-specific paths.
func normalizeTempPaths(s, tmpDir string) string {
	if tmpDir != "" {
		s = strings.ReplaceAll(s, tmpDir, "$TMPDIR")
	}

	return s
}

// checkDeleted walks the fixture dir for *.deleted markers and asserts
// the corresponding files don't exist in tmpDir.
func checkDeleted(t *testing.T, fixtureDir, tmpDir string) {
	t.Helper()

	srcDir := filepath.Join("testdata", fixtureDir)

	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".deleted") {
			return err
		}

		rel, _ := filepath.Rel(srcDir, path)
		actualRel := strings.TrimSuffix(rel, ".deleted")

		actualPath := filepath.Join(tmpDir, actualRel)

		_, err = os.Stat(actualPath)
		if err == nil {
			t.Errorf("expected %s to be deleted, but it still exists", actualRel)
		}

		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", srcDir, err)
	}
}

// unifiedDiff produces a simple line-by-line diff between two strings.
func unifiedDiff(expected, actual string) string {
	expectedLines := strings.Split(expected, "\n")
	actualLines := strings.Split(actual, "\n")

	var buf strings.Builder
	buf.WriteString("--- expected\n+++ actual\n")

	maxLen := max(len(actualLines), len(expectedLines))

	for i := range maxLen {
		var eLine, aLine string

		haveE, haveA := i < len(expectedLines), i < len(actualLines)
		if haveE {
			eLine = expectedLines[i]
		}

		if haveA {
			aLine = actualLines[i]
		}

		if haveE && haveA && eLine == aLine {
			fmt.Fprintf(&buf, " %s\n", eLine)
		} else {
			if haveE {
				fmt.Fprintf(&buf, "-%s\n", eLine)
			}

			if haveA {
				fmt.Fprintf(&buf, "+%s\n", aLine)
			}
		}
	}

	return buf.String()
}
