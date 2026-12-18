package p

func Free(a int) int { return a } // want `only package example.com/singleuserfunc/q uses Free: move it there with move_symbol {"symbol":"Free","from_package":"example.com/singleuserfunc/p","to_package":"example.com/singleuserfunc/q"}`

func Taken() {} // want `only package example.com/singleuserfunc/q uses Taken: move it there under another name`

func ForTests() {} // want `only the tests of package example.com/singleuserfunc/q use ForTests: move it there`

func Kept() {} //nolint:singleuserfunc // API

func Shared() {}
