package all

import (
	"slices"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/deepequalerrors"
	"golang.org/x/tools/go/analysis/passes/inline"
	"golang.org/x/tools/go/analysis/passes/modernize"
	"golang.org/x/tools/go/analysis/passes/nilness"
	"golang.org/x/tools/go/analysis/passes/sortslice"
	"golang.org/x/tools/go/analysis/passes/unusedwrite"
	"golang.org/x/tools/go/analysis/suite/vet"

	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
)

// Standard holds the passes of go vet, and inline, deepequalerrors, nilness,
// sortslice and unusedwrite. They honour //nolint:govet. Callers of
// analyzers.Run have to leave out those that analyzers.UsesFacts names: without
// the facts of dependencies they report what is not there.
var Standard = suppress.Group("govet", slices.Concat(vet.Suite, []*analysis.Analyzer{
	inline.Analyzer,
	deepequalerrors.Analyzer,
	nilness.Analyzer,
	sortslice.Analyzer,
	unusedwrite.Analyzer,
})...)

// Modernize holds the passes that go fix runs. They honour //nolint:modernize,
// and what Standard says of facts goes for them too.
var Modernize = suppress.Group("modernize", modernize.Suite...)
