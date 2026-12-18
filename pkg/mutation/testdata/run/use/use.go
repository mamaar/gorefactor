package use

import "example.com/run/lib"

func Use(a, b int) bool { return lib.Unreached(a, b) }
