package a

import "runtime"

func g() {
	_ = runtime.GOOS == "plan9" // want `this code is only built for`
	_ = runtime.GOOS == "linux"
	_ = runtime.GOARCH == "wasm"
}
