package missingctx_test

import (
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"testing"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/missingctx"
	"github.com/mamaar/gorefactor/pkg/types"
)

func createTestWorkspace(t *testing.T, src string) *types.Workspace {
	t.Helper()

	fileSet := token.NewFileSet()

	astFile, err := parser.ParseFile(fileSet, "testpkg.go", src, parser.ParseComments)
	if err != nil {
		t.Fatalf("Failed to parse test source: %v", err)
	}

	file := &types.File{
		Path:            "testpkg.go",
		AST:             astFile,
		OriginalContent: []byte(src),
	}

	pkg := &types.Package{
		Name:  "testpkg",
		Path:  "test/testpkg",
		Files: map[string]*types.File{"testpkg.go": file},
	}
	file.Package = pkg

	return &types.Workspace{
		Packages: map[string]*types.Package{"test/testpkg": pkg},
		FileSet:  fileSet,
	}
}

func TestMissingCtx_Violation(t *testing.T) {
	src := `package testpkg

import "context"

func process() {
	ctx := context.TODO()
	_ = ctx
}
`
	ws := createTestWorkspace(t, src)

	rr, err := analyzers.Run(ws, missingctx.Analyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	results, ok := rr.Result.([]*missingctx.Result)
	if !ok {
		t.Fatalf("Expected []*missingctx.Result, got %T", rr.Result)
	}

	if len(results) != 1 {
		t.Fatalf("Expected 1 violation, got %d", len(results))
	}

	v := results[0]
	if v.FunctionName != "process" {
		t.Errorf("Expected function 'process', got %q", v.FunctionName)
	}

	if len(v.ContextCalls) == 0 {
		t.Error("Expected at least one context call to be reported")
	}

	if v.ContextCalls[0] != "context.TODO()" {
		t.Errorf("Expected context call 'context.TODO()', got %q", v.ContextCalls[0])
	}
}

func TestMissingCtx_NoViolationWithContextParam(t *testing.T) {
	src := `package testpkg

import "context"

func process(ctx context.Context) {
	_ = ctx
}
`
	ws := createTestWorkspace(t, src)

	rr, err := analyzers.Run(ws, missingctx.Analyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	results, ok := rr.Result.([]*missingctx.Result)
	if !ok {
		t.Fatalf("Expected []*missingctx.Result, got %T", rr.Result)
	}

	if len(results) != 0 {
		t.Errorf("Expected 0 violations when context param is present, got %d", len(results))
	}
}

func TestMissingCtx_MainAndInitSkipped(t *testing.T) {
	src := `package testpkg

import "context"

func main() {
	ctx := context.Background()
	_ = ctx
}

func init() {
	ctx := context.TODO()
	_ = ctx
}
`
	ws := createTestWorkspace(t, src)

	rr, err := analyzers.Run(ws, missingctx.Analyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	results, ok := rr.Result.([]*missingctx.Result)
	if !ok {
		t.Fatalf("Expected []*missingctx.Result, got %T", rr.Result)
	}

	if len(results) != 0 {
		t.Errorf("Expected 0 violations: main and init should be skipped, got %d", len(results))
	}
}

func TestMissingCtx_SkipsGoTestEntryPoints(t *testing.T) {
	src := `package testpkg

import (
	"context"
	"slices"
	"testing"
)

func TestX(t *testing.T)      { _ = context.Background() }
func BenchmarkX(b *testing.B) { _ = context.Background() }
func FuzzX(f *testing.F)      { _ = context.Background() }
func ExampleX()               { _ = context.Background() }
func Testify()                { _ = context.Background() }
func helper(t *testing.T)     { _ = context.Background() }
`
	fileSet := token.NewFileSet()

	astFile, err := parser.ParseFile(fileSet, "testpkg_test.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}

	file := &types.File{Path: "testpkg_test.go", AST: astFile, OriginalContent: []byte(src)}
	pkg := &types.Package{Name: "testpkg", Path: "test/testpkg", TestFiles: map[string]*types.File{file.Path: file}}
	ws := &types.Workspace{Packages: map[string]*types.Package{"test/testpkg": pkg}, FileSet: fileSet}

	rr, err := analyzers.Run(ws, missingctx.Analyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, r := range rr.Result.([]*missingctx.Result) {
		got = append(got, r.FunctionName)
	}

	want := []string{"Testify", "helper"}
	if !slices.Equal(got, want) {
		t.Fatalf("reported %v, want %v", got, want)
	}
}

func reportedCalls(t *testing.T, src string) map[string][]string {
	t.Helper()

	rr, err := analyzers.Run(createTestWorkspace(t, src), missingctx.Analyzer, "")
	if err != nil {
		t.Fatal(err)
	}

	got := map[string][]string{}
	for _, r := range rr.Result.([]*missingctx.Result) {
		got[r.FunctionName] = r.ContextCalls
	}

	return got
}

// A context whose cancel func is kept beyond the call belongs to work that
// outlives it, so the caller's context would be the wrong parent.
func TestMissingCtx_BackgroundJobWithStoredCancelIsNotReported(t *testing.T) {
	got := reportedCalls(t, `package testpkg

import (
	"context"
	"time"
)

type server struct{ cancel context.CancelFunc }

type job struct{ cancel context.CancelCauseFunc }

func (s *server) viaLocal() {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go run(ctx)
}

func (s *server) direct() {
	var ctx context.Context
	ctx, s.cancel = context.WithTimeout(context.TODO(), time.Second)
	go run(ctx)
}

func literal() *job {
	ctx, cancel := context.WithCancelCause(context.Background())
	go run(ctx)
	return &job{cancel: cancel}
}

func run(ctx context.Context) {}
`)
	if len(got) != 0 {
		t.Errorf("got %v, want none", got)
	}
}

func TestMissingCtx_CancelCalledOrDroppedIsReported(t *testing.T) {
	got := reportedCalls(t, `package testpkg

import (
	"context"
	"time"
)

type server struct{ cancel context.CancelFunc }

func deferred() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	run(ctx)
}

func dropped() {
	ctx, _ := context.WithCancel(context.Background())
	run(ctx)
}

func (s *server) mixed() {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go run(ctx)
	run(context.TODO())
}

func run(ctx context.Context) {}
`)

	want := map[string][]string{
		"deferred": {"context.Background()"},
		"dropped":  {"context.Background()"},
		"mixed":    {"context.TODO()"},
	}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("got %v, want %v", got, want)
	}
}
