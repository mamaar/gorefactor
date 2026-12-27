package a

import "runtime"

func h() {
	_ = runtime.GOOS == "plan9"
	_ = runtime.GOOS == "beos"
}
