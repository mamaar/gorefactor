package all

import (
	"slices"

	"github.com/mamaar/gorefactor/pkg/analyzers/copyloopvar"
	"github.com/mamaar/gorefactor/pkg/analyzers/durationcheck"
	"github.com/mamaar/gorefactor/pkg/analyzers/errcheck"
	"github.com/mamaar/gorefactor/pkg/analyzers/errorlint"
	"github.com/mamaar/gorefactor/pkg/analyzers/gocritic"
	"github.com/mamaar/gorefactor/pkg/analyzers/ineffassign"
	"github.com/mamaar/gorefactor/pkg/analyzers/intrange"
	"github.com/mamaar/gorefactor/pkg/analyzers/makezero"
	"github.com/mamaar/gorefactor/pkg/analyzers/mirror"
	"github.com/mamaar/gorefactor/pkg/analyzers/misspell"
	"github.com/mamaar/gorefactor/pkg/analyzers/predeclared"
	"github.com/mamaar/gorefactor/pkg/analyzers/staticcheck"
	"github.com/mamaar/gorefactor/pkg/analyzers/suppress"
	"github.com/mamaar/gorefactor/pkg/analyzers/thelper"
	"github.com/mamaar/gorefactor/pkg/analyzers/unconvert"
	"github.com/mamaar/gorefactor/pkg/analyzers/unused"
	"github.com/mamaar/gorefactor/pkg/analyzers/usetesting"
	"github.com/mamaar/gorefactor/pkg/analyzers/wastedassign"
	"github.com/mamaar/gorefactor/pkg/analyzers/wsl"
)

// Linters holds the checks that golangci-lint knows by these names, each of
// which a nolint directive can name.
var Linters = slices.Concat(
	suppress.Group("copyloopvar", copyloopvar.Analyzer),
	suppress.Group("durationcheck", durationcheck.Analyzer),
	suppress.Group("errcheck", errcheck.Analyzer),
	suppress.Group("errorlint", errorlint.Analyzer),
	suppress.Group("gocritic", gocritic.Analyzer),
	suppress.Group("intrange", intrange.Analyzer),
	suppress.Group("ineffassign", ineffassign.Analyzer),
	suppress.Group("makezero", makezero.Analyzer),
	suppress.Group("mirror", mirror.Analyzer),
	suppress.Group("misspell", misspell.Analyzer),
	suppress.Group("predeclared", predeclared.Analyzer),
	suppress.Group("staticcheck", staticcheck.Analyzers...),
	suppress.Group("thelper", thelper.Analyzer),
	suppress.Group("unconvert", unconvert.Analyzer),
	suppress.Group("unused", unused.Analyzer),
	suppress.Group("usetesting", usetesting.Analyzer),
	suppress.Group("wastedassign", wastedassign.Analyzer),
	suppress.Group("wsl_v5", wsl.Analyzer),
)

// What two checks would report alike, one reports.
func init() {
	suppress.Alias(staticcheck.S1029, "SA6003")
	suppress.Alias(staticcheck.QF1011, "ST1023")
	suppress.Alias(staticcheck.SA1018, "gocritic")
}
