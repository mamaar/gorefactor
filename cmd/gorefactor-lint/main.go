// Command gorefactor-lint runs gorefactor's analyzers as a standalone linter.
package main

import (
	"golang.org/x/tools/go/analysis/multichecker"

	"github.com/mamaar/gorefactor/pkg/analyzers/suite"
)

func main() {
	multichecker.Main(suite.Analyzers...)
}
