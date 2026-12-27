package a

import "strings"

func f(s []string, x string) {
	strings.NewReplacer("a")              // want `odd number of elements`
	strings.NewReplacer("a", "b", x)      // want `odd number of elements`
	strings.NewReplacer([]string{"a"}...) // want `odd number of elements`
	strings.NewReplacer()
	strings.NewReplacer("a", "b")
	strings.NewReplacer(s...)
	strings.NewReplacer([]string{"a", "b"}...)
}
