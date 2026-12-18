package p

func Used() {}

func Dead() {} // want `exported function Dead is not used in the module: delete it with safe_delete {"symbol":"Dead","source_file":"p/p.go"}`

const Max = 1 // want `exported constant Max is not used in the module`

type T struct{}

func (T) Used() {}

func (T) Gone() {} // want `exported method T.Gone is not used in the module: delete it with safe_delete {"symbol":"T.Gone","source_file":"p/p.go"}`

// The interface it satisfies keeps it.
func (T) String() string { return "" }

type Orphan struct{} // want `exported type Orphan is not used in the module`

func (Orphan) Method() {}

func OnlyTested() {} // want `exported function OnlyTested is only used by its package's tests: unexport it, or delete it with them`

func First() { Second() } // want `exported function First is not used in the module`

func Second() {} // want `exported function Second is only used by unused code: delete them together`

func Kept() {} //nolint:unusedexport // API

func unexported() {}
