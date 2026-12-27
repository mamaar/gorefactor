package own

// Deprecated: no.
func OldFunc() {} // want OldFunc:"Deprecated: no."

func inside() { OldFunc() }
