// Package module gives analyzers answers that take every package of a module:
// who uses a declaration. Facts cannot carry them, as they flow from a package
// to its importers.
package module

import (
	"cmp"
	"fmt"
	"go/token"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"

	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/refactor"
)

// Module answers questions about a loaded workspace, each computed once. Its
// answers cover every build configuration.
type Module struct {
	root string

	UnusedExports       func() ([]refactor.UnusedFinding, error)
	UnusedParams        func() ([]refactor.UnusedParamFinding, error)
	SameArguments       func() ([]refactor.SameArgumentFinding, error)
	SoleImplementations func() ([]refactor.SoleImplementationFinding, error)
	SoleUsers           func() ([]refactor.SoleUserFinding, error)
}

// Of returns the module engine has loaded. It does not see later changes.
func Of(engine *refactor.DefaultEngine) *Module {
	return &Module{
		root: engine.WorkspaceSet().Primary().Workspace.RootPath,
		UnusedExports: sync.OnceValues(func() ([]refactor.UnusedFinding, error) {
			report, err := engine.UnusedAcrossConfigs(refactor.UnusedRequest{IncludeExported: true, KeepTestSupport: true})
			if err != nil {
				return nil, err
			}

			return slices.DeleteFunc(report.Unused, func(f refactor.UnusedFinding) bool { return !f.Symbol.Exported }), nil
		}),
		UnusedParams: sync.OnceValues(func() ([]refactor.UnusedParamFinding, error) {
			report, err := engine.UnusedParamsAcrossConfigs(refactor.UnusedParamsRequest{})
			if err != nil {
				return nil, err
			}

			return report.Findings, nil
		}),
		SameArguments:       sync.OnceValues(engine.SameArgumentsAcrossConfigs),
		SoleImplementations: sync.OnceValues(engine.SoleImplementationsAcrossConfigs),
		SoleUsers:           sync.OnceValues(engine.SoleUsersAcrossConfigs),
	}
}

// Analyzer returns the *Module around the package of the pass, nil for a package
// that is in none, such as the main package go test generates. It loads each
// module once per process; analyzers.Run passes in a loaded one instead.
var Analyzer = &analysis.Analyzer{
	Name:             "module",
	RunDespiteErrors: true,
	Doc:              "loads the module of a package for other analyzers",
	Run:              run,
	ResultType:       reflect.TypeFor[*Module](),
}

// loaded maps a root directory to a func() (*Module, error).
var loaded sync.Map

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		root, ok := rootAbove(filepath.Dir(pass.Fset.File(file.FileStart).Name()))
		if !ok {
			continue
		}

		load, _ := loaded.LoadOrStore(root, sync.OnceValues(func() (*Module, error) { return loadFrom(root) }))

		return load.(func() (*Module, error))()
	}

	return (*Module)(nil), nil
}

func loadFrom(root string) (*Module, error) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := refactor.CreateEngineWithConfig(&refactor.EngineConfig{}, logger).(*refactor.DefaultEngine)

	_, err := engine.LoadWorkspace(root)
	if err != nil {
		return nil, fmt.Errorf("load module at %s: %w", root, err)
	}

	return Of(engine), nil
}

// rootAbove returns the nearest directory from dir upwards that has a go.mod.
func rootAbove(dir string) (string, bool) {
	for {
		_, err := os.Stat(filepath.Join(dir, "go.mod"))
		if err == nil {
			return dir, true
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}

		dir = parent
	}
}

// Rel returns file the way the MCP tools accept it: relative to the root.
func (m *Module) Rel(file string) string {
	rel, err := filepath.Rel(m.root, file)
	if err != nil {
		return file
	}

	return filepath.ToSlash(rel)
}

// Pos returns where line and column of the named file are in pass. It returns
// false if the pass does not cover the file.
func Pos(pass *analysis.Pass, file string, line, column int) (token.Pos, bool) {
	for _, f := range pass.Files {
		tf := pass.Fset.File(f.FileStart)
		if tf.Name() == file && 1 <= line && line <= tf.LineCount() {
			return tf.LineStart(line) + token.Pos(cmp.Or(column, 1)-1), true
		}
	}

	return token.NoPos, false
}
