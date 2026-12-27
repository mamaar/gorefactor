package a

import "fmt"

const k = "k"

func f(s string, l []any) {
	_ = fmt.Sprintf("a") // want `unnecessary use of fmt.Sprintf`
	_ = fmt.Sprint("a")  // want `unnecessary use of fmt.Sprint`
	_ = fmt.Sprintf("a%%")
	_ = fmt.Sprintf("a%d")
	_ = fmt.Sprintf(s)
	_ = fmt.Sprintf(k)
	_ = fmt.Sprintf("a" + "b")
	_ = fmt.Sprintf("a", l...)
	_ = fmt.Errorf("a")
}
