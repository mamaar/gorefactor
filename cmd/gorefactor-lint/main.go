// Command gorefactor-lint runs gorefactor's analyzers as a standalone linter.
package main

import (
	"golang.org/x/tools/go/analysis/multichecker"

	"github.com/mamaar/gorefactor/pkg/analyzers/all"
)

func main() {
	multichecker.Main(all.Analyzers...)
}
