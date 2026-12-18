package main

import (
	"fmt"

	"example.com/unusedexport/p"
)

func main() {
	p.Used()

	t := p.T{}
	t.Used()
	fmt.Println(t)
}
