package a

import (
	"bytes"
	"strings"
)

const all = -1

func f(s string, b []byte) {
	_ = strings.Replace(s, "a", "b", -1)  // want `could use strings.ReplaceAll instead`
	_ = bytes.Replace(b, b, b, -1)        // want `could use bytes.ReplaceAll instead`
	_ = strings.SplitN(s, "a", -1)        // want `could use strings.Split instead`
	_ = strings.SplitAfterN(s, "a", -1)   // want `could use strings.SplitAfter instead`
	_ = bytes.SplitN(b, b, -1)            // want `could use bytes.Split instead`
	_ = strings.Replace(s, "a", "b", all) // the name may mean more than -1
	_ = strings.Replace(s, "a", "b", -2)
	_ = strings.Replace(s, "a", "b", 1)
}

var global = strings.Replace("a", "a", "b", -1) // want `strings.ReplaceAll`
