// Package suite joins gorefactor's analyzers with the standard
// ones into what gorefactor-lint runs.
package suite

import (
	"slices"

	"github.com/mamaar/gorefactor/pkg/analyzers"
	"github.com/mamaar/gorefactor/pkg/analyzers/all"
	"github.com/mamaar/gorefactor/pkg/analyzers/nolintlint"
)

var linters = slices.Concat(all.Analyzers, all.Standard, all.Modernize, all.Linters)

// Analyzers is every linter, and nolintlint to judge directives by them.
var Analyzers = append(slices.Clone(linters), nolintlint.New(linters))

// WithoutFacts is Analyzers without those that need facts about dependencies,
// which analyzers.Run does not have.
var WithoutFacts = slices.DeleteFunc(slices.Clone(Analyzers), analyzers.UsesFacts)
