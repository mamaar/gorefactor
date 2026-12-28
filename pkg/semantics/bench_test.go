package semantics

import (
	"io"
	"log/slog"
	"testing"

	"golang.org/x/tools/go/ssa"

	"github.com/mamaar/gorefactor/pkg/analysis"
)

func repoView(b *testing.B) *analysis.View {
	b.Helper()

	set, err := analysis.LoadWorkspaceSet("../..", analysis.DefaultBuildConfig(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		b.Fatal(err)
	}

	v := set.Primary()
	v.Parser.EnsureAllTypeChecked(v.Workspace)

	return v
}

func buildRepo(b *testing.B, v *analysis.View) *Program {
	b.Helper()

	p, err := build(v.Workspace, false)
	if err != nil {
		b.Fatal(err)
	}

	return p
}

// BenchmarkBuild builds the SSA form of this repository.
func BenchmarkBuild(b *testing.B) {
	v := repoView(b)
	b.ReportAllocs()

	for b.Loop() {
		buildRepo(b, v)
	}
}

// BenchmarkSites resolves every call of this repository.
func BenchmarkSites(b *testing.B) {
	p := buildRepo(b, repoView(b))
	b.ReportAllocs()

	for b.Loop() {
		p.graph = nil
		p.sites()
	}
}

// BenchmarkSummarize computes the summary of every function of this repository.
func BenchmarkSummarize(b *testing.B) {
	p := buildRepo(b, repoView(b))
	p.sites()
	b.ReportAllocs()

	for b.Loop() {
		p.summaries = make(map[*ssa.Function]*summary)
		p.summarize(p.funcs)
	}
}
