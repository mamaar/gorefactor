// Package all lists gorefactor's own analyzers and those of golang.org/x/tools.
package all

import (
	"golang.org/x/tools/go/analysis"

	"github.com/mamaar/gorefactor/pkg/analyzers/adjacentliterals"
	"github.com/mamaar/gorefactor/pkg/analyzers/booleanbranch"
	"github.com/mamaar/gorefactor/pkg/analyzers/boolparam"
	"github.com/mamaar/gorefactor/pkg/analyzers/boolsimplify"
	"github.com/mamaar/gorefactor/pkg/analyzers/complexity"
	"github.com/mamaar/gorefactor/pkg/analyzers/ctxbackground"
	"github.com/mamaar/gorefactor/pkg/analyzers/deepifelse"
	"github.com/mamaar/gorefactor/pkg/analyzers/earlyreturn"
	"github.com/mamaar/gorefactor/pkg/analyzers/envbool"
	"github.com/mamaar/gorefactor/pkg/analyzers/errmsgstyle"
	"github.com/mamaar/gorefactor/pkg/analyzers/errorwrap"
	"github.com/mamaar/gorefactor/pkg/analyzers/getterprefix"
	"github.com/mamaar/gorefactor/pkg/analyzers/ifinit"
	"github.com/mamaar/gorefactor/pkg/analyzers/missingctx"
	"github.com/mamaar/gorefactor/pkg/analyzers/nilnil"
	"github.com/mamaar/gorefactor/pkg/analyzers/nilreceiver"
	"github.com/mamaar/gorefactor/pkg/analyzers/paramcount"
	"github.com/mamaar/gorefactor/pkg/analyzers/receivername"
	"github.com/mamaar/gorefactor/pkg/analyzers/resultcount"
	"github.com/mamaar/gorefactor/pkg/analyzers/singleimpliface"
	"github.com/mamaar/gorefactor/pkg/analyzers/singleuserfunc"
	"github.com/mamaar/gorefactor/pkg/analyzers/switchchain"
	"github.com/mamaar/gorefactor/pkg/analyzers/unusedexport"
	"github.com/mamaar/gorefactor/pkg/analyzers/unusedparam"
	"github.com/mamaar/gorefactor/pkg/analyzers/writeonly"
)

// Analyzers is gorefactor's own. The golangci-lint plugin runs them without those
// that require module.Analyzer; package suite adds the others gorefactor-lint runs.
var Analyzers = []*analysis.Analyzer{
	adjacentliterals.Analyzer,
	booleanbranch.Analyzer,
	boolparam.Analyzer,
	boolsimplify.Analyzer,
	complexity.Analyzer,
	ctxbackground.Analyzer,
	deepifelse.Analyzer,
	earlyreturn.Analyzer,
	envbool.Analyzer,
	errmsgstyle.Analyzer,
	errorwrap.Analyzer,
	getterprefix.Analyzer,
	ifinit.Analyzer,
	missingctx.Analyzer,
	nilnil.Analyzer,
	nilreceiver.Analyzer,
	paramcount.Analyzer,
	receivername.Analyzer,
	resultcount.Analyzer,
	singleimpliface.Analyzer,
	singleuserfunc.Analyzer,
	switchchain.Analyzer,
	unusedexport.Analyzer,
	unusedparam.Analyzer,
	writeonly.Analyzer,
}
