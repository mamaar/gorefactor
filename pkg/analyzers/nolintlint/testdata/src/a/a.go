package a

func badUsed() {} //nolint:probe // reason

func badGroup() {} //nolint:family

func badMember() {} //nolint:member

func badAny() {} //nolint // reason

func badBoth() {} //nolint:probe,family

func badHalf() {} //nolint:probe

func fine() {} //nolint:probe // want "directive `//nolint:probe // want .* is unused for linter \"probe\""

func fineGroup() {} //nolint:family // want `is unused for linter "family"`

func fineAny() {} //nolint // want `is unused`

func fineUnknown() {} //nolint:gosec // golangci-lint may run it

func fineListed() {} //nolint:probe,gosec // want `is unused for linter "probe"`

func fineExempt() {} //nolint:probe,nolintlint // kept on purpose

func badSpace() {} // nolint:probe // want `should be written without leading space`

func badSyntax() {} //nolint:probe because // want `should match`

// nolintlint is a word here, and so is "nolint" in prose.
func prose() {}

//nolint:probe // covers the declaration below
func badBelow() {
	println()
}
