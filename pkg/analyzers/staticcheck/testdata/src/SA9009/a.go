package a

// go:noinline // want `ineffectual compiler directive`
func f() {}

// go:noescape // want `ineffectual compiler directive`
func g() {}

// go:build lines are what decides which files are built.
func h() {}

//go:noinline
func i() {}

// see go:generate
func j() {}

// go:generate stringer -type=t // want `ineffectual compiler directive`
func k() {}
