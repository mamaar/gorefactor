//go:build linux && !arm64

package a

import "runtime"

func f() {
	_ = runtime.GOOS == "windows" // want `this code is only built for`
	_ = runtime.GOOS != "darwin"  // want `this code is only built for`
	_ = runtime.GOARCH == "arm64" // want `this code is only built for`
	_ = runtime.GOOS == "linux"
	_ = runtime.GOARCH == "amd64"
	_ = runtime.GOARCH == "386"
	switch runtime.GOOS {
	case "linux":
	}
}
