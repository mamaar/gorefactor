package a

import "fmt"

// go vet reports this one.
func g(s string) {
	fmt.Printf(s)
}
