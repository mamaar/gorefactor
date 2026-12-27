package a

import (
	"fmt" // want `package "fmt" is being imported more than once`
	. "fmt"
	f2 "fmt"
	"strings"
	_ "strings"
)

var _ = fmt.Sprint
var _ = f2.Sprint
var _ = Sprint
var _ = strings.ToUpper
